#!/usr/bin/env python3
"""Read-only, bounded query for retained Runtime answer diagnostics."""

from __future__ import annotations

import argparse
import ctypes
from ctypes import wintypes
from datetime import datetime
import importlib.util
import json
import os
import re
import selectors
import signal
import subprocess
import sys
import time
from pathlib import Path
from uuid import UUID

MAX_OUTPUT_BYTES = 1024 * 1024
MAX_CONTAINER_OUTPUT_BYTES = 900 * 1024
MAX_INPUT_BYTES = 80 * 1024 * 1024
MAX_LINE_BYTES = 8 * 1024
MAX_RECORDS = 1024
TIMEOUT_SECONDS = 15

_VALIDATION_CODES = {
    "invalid_json", "missing_field", "unexpected_field", "invalid_enum", "invalid_type",
    "invalid_length", "schema_mismatch", "validator_error", "checker_approved_has_issues",
    "checker_approved_has_clarification", "checker_not_checked", "checker_revision_missing_issues",
    "checker_revision_has_clarification", "checker_clarification_missing", "checker_clarification_has_issues",
}
_CALCULATION_CODES = {"input_rejected", "execution_failed", "scope_unproven", "variable_ambiguous", "verification_incomplete"}

# The container performs fixed-path scanning and identity filtering. Raw log
# lines never cross the process boundary.
_CONTAINER_READER = r'''
import json, os, sys, re
from pathlib import Path
from uuid import UUID
from datetime import datetime
args = sys.argv[1:]
validation_codes = __VALIDATION_CODES__
calculation_codes = __CALCULATION_CODES__
def arg_value(name):
    try: return args[args.index(name) + 1]
    except (ValueError, IndexError): return None
run_id, request_id = arg_value("--run-id"), arg_value("--request-id")
root = Path("/app/logs")
status, bad, used, records = "complete_scan", 0, 0, []
files = []
try:
    scanned_entries = 0
    for path in root.iterdir():
        scanned_entries += 1
        if scanned_entries > 4096:
            status = "truncated"
            break
        if path.name.startswith("answer_diagnostic.jsonl") and path.is_file() and not path.is_symlink():
            files.append(path)
            if len(files) > 8:
                status = "truncated"
                files = files[:8]
                break
    files.sort(key=lambda p: p.stat().st_mtime, reverse=True)
except OSError:
    status = "unavailable"
allowed = {
 "calculation_failure": {"role", "sequence", "replayed", "items"},
 "stage_result": {"stage", "outcome", "attempt", "decision", "checks_total", "checks_skipped", "blocked"},
 "outlet_selected": {"outlet", "fallback_reasons"},
 "generation_end": {"status", "truncated"},
 "dual_path_stage": {"role", "stage", "status", "action", "sequence", "duration_ms"},
 "dual_path_failure": {"failure_kind", "failure_code", "last_observed_role", "last_observed_stage", "last_observed_status", "last_model_role", "last_model_stage", "last_model_status", "records_scope", "attempt_records_available", "attempt_records_count", "attempts", "attempts_truncated", "truncated"},
 "dual_path_result_prepared": {"execution_path", "result_kind", "check_strength", "termination_reason", "upgraded_from_simple", "solver_turns_started", "model_requests_started", "tool_calls_started", "verification_turns_started", "revision_count", "charged_tokens", "usage_estimated"},
 "input_rejected": {"invalid_fields"},
}
def valid_uuid(value, allow_invalid=False):
    if allow_invalid and value == "invalid": return True
    if type(value) is not str: return False
    try: UUID(value); return True
    except (ValueError, AttributeError, TypeError): return False
def valid_base(obj):
    timestamp = obj.get("timestamp")
    if type(timestamp) is not str or len(timestamp) > 40 or not re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6})?Z", timestamp): return False
    try: datetime.fromisoformat(timestamp.replace("Z", "+00:00"))
    except ValueError: return False
    return (type(obj.get("schema_version")) is int and obj.get("schema_version") == 1
        and valid_uuid(obj.get("request_id"), True)
        and (obj.get("run_id") is None or valid_uuid(obj.get("run_id")))
        and type(obj.get("seq")) is int and obj["seq"] >= 1
        and type(obj.get("elapsed_ms")) is int and obj["elapsed_ms"] >= 0)
for path in files:
    try: stream = path.open("rb")
    except OSError: status = "unavailable"; break
    with stream:
      while True:
        remaining = 80 * 1024 * 1024 - used
        if remaining <= 0:
            status = "truncated"; break
        raw = stream.readline(min(8193, remaining + 1))
        if not raw: break
        used += len(raw)
        if len(raw) > 8192 or len(raw) > remaining:
            status = "truncated"; break
        try:
            obj = json.loads(raw)
            if type(obj) is not dict:
                bad += 1; continue
            event = obj.get("event")
            if type(event) is not str or event not in allowed or not valid_base(obj):
                bad += 1; continue
            if request_id and obj.get("request_id") != request_id: continue
            if run_id and obj.get("run_id") != run_id: continue
            base = {k: obj[k] for k in ("schema_version", "timestamp", "request_id", "run_id", "seq", "elapsed_ms", "event") if k in obj}
            for key in allowed[event]:
                if key in obj: base[key] = obj[key]
            invalid_fields = obj.get("invalid_fields", [])
            valid_invalid_names = {"stage", "outcome", "decision", "attempt", "checks_total", "checks_skipped", "blocked", "outlet", "fallback_reasons", "execution_path", "result_kind", "check_strength", "termination_reason", "upgraded_from_simple", "solver_turns_started", "model_requests_started", "tool_calls_started", "verification_turns_started", "revision_count", "charged_tokens", "usage_estimated"}
            if (type(invalid_fields) is not list or len(invalid_fields) > 16
                or any(type(name) is not str or name not in valid_invalid_names for name in invalid_fields)):
                bad += 1; continue
            if invalid_fields:
                base["invalid_fields"] = invalid_fields
            if event == "input_rejected" and not invalid_fields:
                bad += 1; continue
            if event == "generation_end" and "truncated" in obj:
                if type(obj["truncated"]) is not bool: bad += 1; continue
                base["truncated"] = obj["truncated"]
            if event == "stage_result":
                if (type(obj.get("stage")) is not str or obj.get("stage") not in {"draft_generation", "deterministic_verification", "semantic_verification", "revision", "rendering"}
                    or type(obj.get("outcome")) is not str or obj.get("outcome") not in {"succeeded", "failed", "skipped", "not_run"}
                    or type(obj.get("attempt")) is not int or obj["attempt"] < 1
                    or (obj.get("decision") is not None and (type(obj.get("decision")) is not str or obj.get("decision") not in {"approved", "revision_required", "rejected", "unavailable", "not_applicable"}))
                    or any(obj.get(k) is not None and (type(obj[k]) is not int or obj[k] < 0) for k in ("checks_total", "checks_skipped"))
                    or (obj.get("blocked") is not None and type(obj.get("blocked")) is not bool)
                    or obj.get("stage") not in {"draft_generation", "deterministic_verification", "semantic_verification", "revision", "rendering"}
                    or obj.get("outcome") not in {"succeeded", "failed", "skipped", "not_run"}):
                    bad += 1; continue
            if event == "calculation_failure":
                items = obj.get("items")
                if (type(obj.get("role")) is not str or obj["role"] not in {"solver", "checker"}
                    or type(obj.get("sequence")) is not int or obj["sequence"] < 1
                    or type(obj.get("replayed")) is not bool or type(items) is not list or not 1 <= len(items) <= 16):
                    bad += 1; continue
                seen = set()
                malformed = False
                for item in items:
                    if (type(item) is not dict or set(item) != {"index", "operation", "reason"}
                        or type(item.get("index")) is not int or not 1 <= item["index"] <= 16 or item["index"] in seen
                        or type(item.get("operation")) is not str or item["operation"] not in {"simplify", "differentiate", "integrate", "definite_integral", "limit", "solve"}
                        or type(item.get("reason")) is not str or item["reason"] not in calculation_codes):
                        malformed = True; break
                    seen.add(item["index"])
                if malformed: bad += 1; continue
            if event == "dual_path_result_prepared":
                if (type(obj.get("execution_path")) is not str or obj.get("execution_path") not in {"simple_workflow", "agent"}
                    or type(obj.get("result_kind")) is not str or obj.get("result_kind") not in {"answer", "clarification"}
                    or (obj.get("check_strength") is not None and (type(obj.get("check_strength")) is not str or obj.get("check_strength") not in {"structure", "deterministic", "semantic"}))
                    or type(obj.get("termination_reason")) is not str or obj.get("termination_reason") not in {"answer_released", "clarification_released", "unknown"}):
                    bad += 1; continue
                if any(obj.get(k) is not None and (type(obj[k]) is not int or obj[k] < 0) for k in ("solver_turns_started", "model_requests_started", "tool_calls_started", "verification_turns_started", "revision_count", "charged_tokens")):
                    bad += 1; continue
                if type(obj.get("upgraded_from_simple")) is not bool or (obj.get("usage_estimated") is not None and type(obj.get("usage_estimated")) is not bool):
                    bad += 1; continue
            if event == "generation_end" and (type(obj.get("status")) is not str or obj.get("status") not in {"finished", "failed", "cancelled", "closed"}):
                bad += 1; continue
            roles = {"classifier", "simple_generator", "solver", "checker", "system"}
            stages = {"classifying", "retrieving", "observing_image", "calculating", "generating_candidate", "checking", "revising"}
            statuses = {"started", "succeeded", "failed", "skipped"}
            model_codes = {"dual_path_disabled", "version_metadata_missing", "role_not_supported", "role_context_mismatch", "role_purpose_mismatch", "validator_required", "client_binding_mismatch", "transport_settings_mismatch", "run_binding_closed", "client_closed", "json_requirement_invalid", "message_shape_invalid", "context_window_exceeded", "model_output_invalid", "model_output_truncated", "model_output_refused", "model_output_empty", "model_output_shape_invalid", "model_output_finish_unknown", "model_attempt_timeout", "model_dependency_timeout", "model_transport_timeout", "model_transport_connection", "model_transport_rate_limited", "model_transport_server_error", "model_transport_authentication", "model_transport_permission", "model_transport_bad_request", "model_transport_status", "model_transport_unavailable", "model_message_unsupported"}
            if event == "dual_path_stage":
                valid_actions = {"call_tool", "update_state", "submit_candidate", "request_clarification", "submit_verification"}
                if (type(obj.get("role")) is not str or obj["role"] not in roles
                    or type(obj.get("stage")) is not str or obj["stage"] not in stages
                    or type(obj.get("status")) is not str or obj["status"] not in statuses
                    or type(obj.get("sequence")) is not int or obj["sequence"] < 1
                    or (obj.get("action") is not None and (type(obj.get("action")) is not str or obj["action"] not in valid_actions))
                    or (obj.get("duration_ms") is not None and (type(obj["duration_ms"]) is not int or not 0 <= obj["duration_ms"] <= 600000))):
                    bad += 1; continue
            if event == "dual_path_failure":
                attempts = obj.get("attempts")
                count = obj.get("attempt_records_count")
                available = obj.get("attempt_records_available")
                last_role, last_stage, last_status = (obj.get(k) for k in ("last_observed_role", "last_observed_stage", "last_observed_status"))
                model_role, model_stage, model_status = (obj.get(k) for k in ("last_model_role", "last_model_stage", "last_model_status"))
                model_stages = {"classifier": {"classifying"}, "simple_generator": {"generating_candidate"}, "solver": {"generating_candidate", "revising"}, "checker": {"checking"}}
                if (type(obj.get("failure_kind")) is not str or obj["failure_kind"] not in {"model_client_error", "domain_error", "other_error"}
                    or type(obj.get("failure_code")) is not str or obj["failure_code"] not in model_codes | {"unclassified", "evidence_reference_invalid", "upgrade_path_unavailable", "calculation_tool_failed"}
                    or (last_role is not None and (type(last_role) is not str or last_role not in roles))
                    or (last_stage is not None and (type(last_stage) is not str or last_stage not in stages))
                    or (last_status is not None and (type(last_status) is not str or last_status not in statuses))
                    or (model_role is not None and (type(model_role) is not str or model_role not in roles - {"system"}))
                    or (model_stage is not None and (type(model_stage) is not str or model_stage not in stages))
                    or (model_status is not None and (type(model_status) is not str or model_status not in statuses))
                    or ((model_role is None) != (model_stage is None))
                    or ((model_role is None) != (model_status is None))
                    or (model_role is not None and model_stage not in model_stages[model_role])
                    or obj.get("records_scope") != "failed_operation"
                    or type(available) is not bool
                    or (count is not None and (type(count) is not int or count < 0))
                    or (available and count is None) or (not available and count is not None)
                    or type(attempts) is not list or len(attempts) > 3
                    or type(obj.get("attempts_truncated")) is not bool or type(obj.get("truncated")) is not bool):
                    bad += 1; continue
                malformed = False
                for attempt in attempts:
                    if type(attempt) is not dict:
                        malformed = True; break
                    validation = attempt.get("validation_errors", [])
                    if (type(validation) is not list or len(validation) > 8
                        or any(type(code) is not str or code not in validation_codes for code in validation)):
                        malformed = True; break
                    if (attempt.get("role") is not None and attempt.get("role") not in roles - {"system"}
                        or attempt.get("attempt_kind") is not None and attempt.get("attempt_kind") not in {"original", "technical_retry", "format_repair"}
                        or attempt.get("outcome") is not None and attempt.get("outcome") not in {"completed", "truncated", "refused", "empty", "bad_shape", "unknown_finish_reason"}
                        or attempt.get("finish_label") is not None and attempt.get("finish_label") not in {"stop", "length", "content_filter", "tool_calls_unsupported", "unknown_finish_reason", "refusal", "empty_content", "shape_invalid", "content_too_large", "content_encoding_invalid"}
                        or attempt.get("failure_code") is not None and attempt.get("failure_code") not in model_codes
                        or attempt.get("duration_ms") is not None and (type(attempt.get("duration_ms")) is not int or not 0 <= attempt["duration_ms"] <= 600000)
                        or attempt.get("charged_tokens") is not None and (type(attempt.get("charged_tokens")) is not int or attempt["charged_tokens"] < 0)
                        or attempt.get("charge_source") is not None and attempt.get("charge_source") not in {"provider_total", "provider_components", "conservative"}
                        or attempt.get("is_estimated") is not None and type(attempt.get("is_estimated")) is not bool):
                        malformed = True; break
                    invalid = attempt.get("invalid_fields", [])
                    if type(invalid) is not list or len(invalid) > 10 or any(type(name) is not str or name not in {"record", "role", "attempt_kind", "outcome", "finish_label", "failure_code", "duration_ms", "charge", "validation_errors"} for name in invalid):
                        malformed = True; break
                    charge_fields = (attempt.get("charged_tokens"), attempt.get("charge_source"), attempt.get("is_estimated"))
                    if ((charge_fields[0] is None) != (charge_fields[1] is None)
                        or (charge_fields[0] is None) != (charge_fields[2] is None)
                        or (charge_fields[1] is not None and charge_fields[2] is not (charge_fields[1] == "conservative"))):
                        malformed = True; break
                if (malformed or (available and len(attempts) != min(count, 3))
                    or (not available and attempts)
                    or obj["attempts_truncated"] is not (available and count is not None and count > 3)
                    or (obj["failure_kind"] == "model_client_error" and obj["failure_code"] not in model_codes | {"unclassified"})
                    or (obj["failure_kind"] == "domain_error" and (obj["failure_code"] not in {"evidence_reference_invalid", "upgrade_path_unavailable", "calculation_tool_failed"} or available))
                    or (obj["failure_kind"] == "other_error" and (obj["failure_code"] != "unclassified" or available))):
                    bad += 1; continue
                attempt_fields = {"role", "attempt_kind", "outcome", "finish_label", "failure_code", "duration_ms", "charged_tokens", "charge_source", "is_estimated", "invalid_fields", "validation_errors"}
                base["attempts"] = [
                    {name: attempt[name] for name in attempt_fields if name in attempt}
                    for attempt in attempts
                ]
            if event == "outlet_selected":
                reasons = obj.get("fallback_reasons")
                if (type(obj.get("outlet")) is not str or obj.get("outlet") not in {"legacy_structured", "legacy_free_text"}
                    or type(reasons) is not list or len(reasons) > 8
                    or any(type(reason) is not str or reason not in {"draft_unavailable", "deterministic_blocked", "semantic_not_approved", "semantic_unavailable", "revision_failed", "render_failed", "render_empty", "unclassified"} for reason in reasons)):
                    bad += 1; continue
            if event == "input_rejected":
                pass
            candidate = records + [base]
            bounded = json.dumps({"scan_status":status,"matches":len(candidate),"bad_lines":bad,"ambiguous":False,"records":candidate}, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
            if len(candidate) > 1024 or len(bounded) > 900 * 1024:
                status = "truncated"; break
            records.append(base)
        except Exception:
            bad += 1
      if status != "complete_scan": break
records.sort(key=lambda item: (item.get("request_id", ""), item.get("run_id") or "", item.get("seq", -1)))
seqs, ambiguous = set(), False
for item in records:
    key = (item.get("request_id"), item.get("run_id"), item.get("seq"))
    if key in seqs: ambiguous = True
    seqs.add(key)
result = {"scan_status": status, "matches": len(records), "bad_lines": bad, "ambiguous": ambiguous, "records": records}
encoded = json.dumps(result, ensure_ascii=False, separators=(",", ":"))
if len(encoded.encode("utf-8")) > 900 * 1024:
    encoded = json.dumps({"scan_status":"truncated","matches":0,"bad_lines":bad,"ambiguous":False,"records":[]}, separators=(",", ":"))
print(encoded)
'''
_CONTAINER_READER = _CONTAINER_READER.replace("__VALIDATION_CODES__", repr(_VALIDATION_CODES))
_CONTAINER_READER = _CONTAINER_READER.replace("__CALCULATION_CODES__", repr(_CALCULATION_CODES))


def _validated_uuid(value: str | None, option: str) -> str | None:
    if value is None:
        return None
    try:
        return str(UUID(value))
    except (ValueError, AttributeError) as exc:
        raise ValueError(f"{option} 必须是 UUID") from exc


def _safe_result(
    payload: object,
    *,
    run_id: str | None = None,
    request_id: str | None = None,
) -> dict[str, object]:
    if not isinstance(payload, dict):
        raise ValueError("查询结果格式无效")
    status = payload.get("scan_status")
    if type(status) is not str or status not in {"complete_scan", "truncated", "unavailable"}:
        status = "unavailable"
    safe = {
        "scan_status": status,
        "matches": 0,
        "bad_lines": payload.get("bad_lines") if type(payload.get("bad_lines")) is int and payload.get("bad_lines") >= 0 else 0,
        "ambiguous": payload.get("ambiguous") is True,
        "records": [],
    }
    records: list[dict[str, object]] = []
    allowed = {
        "calculation_failure": {"role", "sequence", "replayed", "items"},
        "stage_result": {"stage", "outcome", "attempt", "decision", "checks_total", "checks_skipped", "blocked"},
        "outlet_selected": {"outlet", "fallback_reasons"},
        "generation_end": {"status", "truncated"},
        "dual_path_stage": {"role", "stage", "status", "action", "sequence", "duration_ms"},
        "dual_path_failure": {"failure_kind", "failure_code", "last_observed_role", "last_observed_stage", "last_observed_status", "last_model_role", "last_model_stage", "last_model_status", "records_scope", "attempt_records_available", "attempt_records_count", "attempts", "attempts_truncated", "truncated"},
        "dual_path_result_prepared": {"execution_path", "result_kind", "check_strength", "termination_reason", "upgraded_from_simple", "solver_turns_started", "model_requests_started", "tool_calls_started", "verification_turns_started", "revision_count", "charged_tokens", "usage_estimated"},
        "input_rejected": {"invalid_fields"},
    }
    allowed_stages = {"draft_generation", "deterministic_verification", "semantic_verification", "revision", "rendering"}
    allowed_outcomes = {"succeeded", "failed", "skipped", "not_run"}
    allowed_decisions = {"approved", "revision_required", "rejected", "unavailable", "not_applicable"}
    allowed_reasons = {"draft_unavailable", "deterministic_blocked", "semantic_not_approved", "semantic_unavailable", "revision_failed", "render_failed", "render_empty", "unclassified"}
    base_fields = {"schema_version", "timestamp", "request_id", "run_id", "seq", "elapsed_ms", "event"}
    bad_extra = 0
    source_records = payload.get("records", [])
    if type(source_records) is not list:
        source_records = []
        safe["scan_status"] = "unavailable"
    if len(source_records) > MAX_RECORDS:
        safe["scan_status"] = "truncated"
    for item in source_records[:MAX_RECORDS]:
        if not isinstance(item, dict) or type(item.get("event")) is not str or item.get("event") not in allowed:
            bad_extra += 1
            continue
        try:
            parsed_request = str(UUID(item["request_id"])) if item.get("request_id") != "invalid" else "invalid"
            parsed_run = str(UUID(item["run_id"])) if item.get("run_id") is not None else None
            timestamp = item["timestamp"]
            if not isinstance(timestamp, str) or len(timestamp) > 40 or not re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6})?Z", timestamp):
                raise ValueError
            datetime.fromisoformat(timestamp.replace("Z", "+00:00"))
            if request_id is not None and parsed_request != request_id:
                continue
            if run_id is not None and parsed_run != run_id:
                continue
            if type(item.get("schema_version")) is not int or item["schema_version"] != 1 or type(item.get("seq")) is not int or item["seq"] < 1:
                raise ValueError
            if type(item.get("elapsed_ms")) is not int or item["elapsed_ms"] < 0:
                raise ValueError
            projected = {"schema_version": 1, "timestamp": timestamp, "request_id": parsed_request, "run_id": parsed_run, "seq": item["seq"], "elapsed_ms": item["elapsed_ms"], "event": item["event"]}
            event = item["event"]
            valid_invalid_names = {"stage", "outcome", "decision", "attempt", "checks_total", "checks_skipped", "blocked", "outlet", "fallback_reasons", "execution_path", "result_kind", "check_strength", "termination_reason", "upgraded_from_simple", "solver_turns_started", "model_requests_started", "tool_calls_started", "verification_turns_started", "revision_count", "charged_tokens", "usage_estimated"}
            invalid_fields = item.get("invalid_fields", [])
            if (type(invalid_fields) is not list or len(invalid_fields) > 16
                or any(type(name) is not str or name not in valid_invalid_names for name in invalid_fields)):
                raise ValueError
            if invalid_fields:
                projected["invalid_fields"] = invalid_fields
            if event == "input_rejected" and not invalid_fields:
                raise ValueError
            if event == "calculation_failure":
                items = item.get("items")
                if (type(item.get("role")) is not str or item["role"] not in {"solver", "checker"}
                    or type(item.get("sequence")) is not int or item["sequence"] < 1
                    or type(item.get("replayed")) is not bool or type(items) is not list or not 1 <= len(items) <= 16):
                    raise ValueError
                seen = set()
                for row in items:
                    if (type(row) is not dict or set(row) != {"index", "operation", "reason"}
                        or type(row.get("index")) is not int or not 1 <= row["index"] <= 16 or row["index"] in seen
                        or type(row.get("operation")) is not str or row["operation"] not in {"simplify", "differentiate", "integrate", "definite_integral", "limit", "solve"}
                        or type(row.get("reason")) is not str or row["reason"] not in _CALCULATION_CODES):
                        raise ValueError
                    seen.add(row["index"])
                projected.update({"role": item["role"], "sequence": item["sequence"],
                                  "replayed": item["replayed"], "items": [dict(row) for row in items]})
            elif event == "stage_result":
                if type(item.get("stage")) is not str or item.get("stage") not in allowed_stages or type(item.get("outcome")) is not str or item.get("outcome") not in allowed_outcomes or type(item.get("attempt")) is not int or item["attempt"] < 1:
                    raise ValueError
                projected.update({"stage": item["stage"], "outcome": item["outcome"], "attempt": item["attempt"]})
                decision = item.get("decision")
                if decision is not None and (type(decision) is not str or decision not in allowed_decisions):
                    raise ValueError
                projected["decision"] = decision
                for name in ("checks_total", "checks_skipped"):
                    value = item.get(name)
                    if value is not None and (type(value) is not int or value < 0):
                        raise ValueError
                    projected[name] = value
                blocked = item.get("blocked")
                if blocked is not None and type(blocked) is not bool:
                    raise ValueError
                projected["blocked"] = blocked
            elif event == "outlet_selected":
                if type(item.get("outlet")) is not str or item.get("outlet") not in {"legacy_structured", "legacy_free_text"}:
                    raise ValueError
                reasons = item.get("fallback_reasons")
                if not isinstance(reasons, list) or len(reasons) > 8 or any(type(reason) is not str or reason not in allowed_reasons for reason in reasons):
                    raise ValueError
                projected.update({"outlet": item["outlet"], "fallback_reasons": reasons})
            elif event == "input_rejected":
                pass
            elif event == "generation_end":
                if type(item.get("status")) is not str or item.get("status") not in {"finished", "failed", "cancelled", "closed"}:
                    raise ValueError
                projected["status"] = item["status"]
                if "truncated" in item:
                    if type(item["truncated"]) is not bool:
                        raise ValueError
                    projected["truncated"] = item["truncated"]
            elif event == "dual_path_stage":
                roles = {"classifier", "simple_generator", "solver", "checker", "system"}
                stages = {"classifying", "retrieving", "observing_image", "calculating", "generating_candidate", "checking", "revising"}
                statuses = {"started", "succeeded", "failed", "skipped"}
                valid_actions = {"call_tool", "update_state", "submit_candidate", "request_clarification", "submit_verification"}
                if (type(item.get("role")) is not str or item["role"] not in roles
                    or type(item.get("stage")) is not str or item["stage"] not in stages
                    or type(item.get("status")) is not str or item["status"] not in statuses
                    or type(item.get("sequence")) is not int or item["sequence"] < 1
                    or (item.get("action") is not None and (type(item.get("action")) is not str or item["action"] not in valid_actions))
                    or (item.get("duration_ms") is not None and (type(item["duration_ms"]) is not int or not 0 <= item["duration_ms"] <= 600000))):
                    raise ValueError
                projected.update({name: item.get(name) for name in allowed[event]})
            elif event == "dual_path_failure":
                roles = {"classifier", "simple_generator", "solver", "checker", "system"}
                stages = {"classifying", "retrieving", "observing_image", "calculating", "generating_candidate", "checking", "revising"}
                statuses = {"started", "succeeded", "failed", "skipped"}
                model_codes = {"dual_path_disabled", "version_metadata_missing", "role_not_supported", "role_context_mismatch", "role_purpose_mismatch", "validator_required", "client_binding_mismatch", "transport_settings_mismatch", "run_binding_closed", "client_closed", "json_requirement_invalid", "message_shape_invalid", "context_window_exceeded", "model_output_invalid", "model_output_truncated", "model_output_refused", "model_output_empty", "model_output_shape_invalid", "model_output_finish_unknown", "model_attempt_timeout", "model_dependency_timeout", "model_transport_timeout", "model_transport_connection", "model_transport_rate_limited", "model_transport_server_error", "model_transport_authentication", "model_transport_permission", "model_transport_bad_request", "model_transport_status", "model_transport_unavailable", "model_message_unsupported"}
                attempts = item.get("attempts")
                count = item.get("attempt_records_count")
                available = item.get("attempt_records_available")
                last_role, last_stage, last_status = (item.get(k) for k in ("last_observed_role", "last_observed_stage", "last_observed_status"))
                model_role, model_stage, model_status = (item.get(k) for k in ("last_model_role", "last_model_stage", "last_model_status"))
                model_stages = {"classifier": {"classifying"}, "simple_generator": {"generating_candidate"}, "solver": {"generating_candidate", "revising"}, "checker": {"checking"}}
                if (type(item.get("failure_kind")) is not str or item["failure_kind"] not in {"model_client_error", "domain_error", "other_error"}
                    or type(item.get("failure_code")) is not str or item["failure_code"] not in model_codes | {"unclassified", "evidence_reference_invalid", "upgrade_path_unavailable", "calculation_tool_failed"}
                    or (last_role is not None and (type(last_role) is not str or last_role not in roles))
                    or (last_stage is not None and (type(last_stage) is not str or last_stage not in stages))
                    or (last_status is not None and (type(last_status) is not str or last_status not in statuses))
                    or (model_role is not None and (type(model_role) is not str or model_role not in roles - {"system"}))
                    or (model_stage is not None and (type(model_stage) is not str or model_stage not in stages))
                    or (model_status is not None and (type(model_status) is not str or model_status not in statuses))
                    or ((model_role is None) != (model_stage is None))
                    or ((model_role is None) != (model_status is None))
                    or (model_role is not None and model_stage not in model_stages[model_role])
                    or item.get("records_scope") != "failed_operation"
                    or type(available) is not bool
                    or (count is not None and (type(count) is not int or count < 0))
                    or (available and count is None) or (not available and count is not None)
                    or type(attempts) is not list or len(attempts) > 3
                    or type(item.get("attempts_truncated")) is not bool or type(item.get("truncated")) is not bool):
                    raise ValueError
                safe_attempts = []
                attempt_fields = {"role", "attempt_kind", "outcome", "finish_label", "failure_code", "duration_ms", "charged_tokens", "charge_source", "is_estimated", "invalid_fields", "validation_errors"}
                for attempt in attempts:
                    if type(attempt) is not dict:
                        raise ValueError
                    validation = attempt.get("validation_errors", [])
                    if (type(validation) is not list or len(validation) > 8
                        or any(type(code) is not str or code not in _VALIDATION_CODES for code in validation)):
                        raise ValueError
                    if (attempt.get("role") is not None and (type(attempt["role"]) is not str or attempt["role"] not in roles - {"system"})
                        or attempt.get("attempt_kind") is not None and (type(attempt["attempt_kind"]) is not str or attempt["attempt_kind"] not in {"original", "technical_retry", "format_repair"})
                        or attempt.get("outcome") is not None and (type(attempt["outcome"]) is not str or attempt["outcome"] not in {"completed", "truncated", "refused", "empty", "bad_shape", "unknown_finish_reason"})
                        or attempt.get("finish_label") is not None and (type(attempt["finish_label"]) is not str or attempt["finish_label"] not in {"stop", "length", "content_filter", "tool_calls_unsupported", "unknown_finish_reason", "refusal", "empty_content", "shape_invalid", "content_too_large", "content_encoding_invalid"})
                        or attempt.get("failure_code") is not None and (type(attempt["failure_code"]) is not str or attempt["failure_code"] not in model_codes)
                        or attempt.get("duration_ms") is not None and (type(attempt["duration_ms"]) is not int or not 0 <= attempt["duration_ms"] <= 600000)
                        or attempt.get("charged_tokens") is not None and (type(attempt["charged_tokens"]) is not int or attempt["charged_tokens"] < 0)
                        or attempt.get("charge_source") is not None and (type(attempt["charge_source"]) is not str or attempt["charge_source"] not in {"provider_total", "provider_components", "conservative"})
                        or attempt.get("is_estimated") is not None and type(attempt["is_estimated"]) is not bool):
                        raise ValueError
                    invalid = attempt.get("invalid_fields", [])
                    if type(invalid) is not list or len(invalid) > 10 or any(type(name) is not str or name not in {"record", "role", "attempt_kind", "outcome", "finish_label", "failure_code", "duration_ms", "charge", "validation_errors"} for name in invalid):
                        raise ValueError
                    charge_values = (attempt.get("charged_tokens"), attempt.get("charge_source"), attempt.get("is_estimated"))
                    if ((charge_values[0] is None) != (charge_values[1] is None)
                        or (charge_values[0] is None) != (charge_values[2] is None)
                        or (charge_values[1] is not None and charge_values[2] is not (charge_values[1] == "conservative"))):
                        raise ValueError
                    safe_attempts.append({name: attempt.get(name) for name in attempt_fields if name in attempt})
                if (available and len(attempts) != min(count, 3)) or (not available and attempts):
                    raise ValueError
                if item["attempts_truncated"] is not (available and count is not None and count > 3):
                    raise ValueError
                if item["failure_kind"] == "other_error" and (item["failure_code"] != "unclassified" or available):
                    raise ValueError
                if item["failure_kind"] == "model_client_error" and item["failure_code"] not in model_codes | {"unclassified"}:
                    raise ValueError
                if item["failure_kind"] == "domain_error" and (item["failure_code"] not in {"evidence_reference_invalid", "upgrade_path_unavailable", "calculation_tool_failed"} or available):
                    raise ValueError
                projected.update({name: item.get(name) for name in allowed[event] if name != "attempts"})
                projected["attempts"] = safe_attempts
            else:
                if type(item.get("execution_path")) is not str or item.get("execution_path") not in {"simple_workflow", "agent"} or type(item.get("result_kind")) is not str or item.get("result_kind") not in {"answer", "clarification"}:
                    raise ValueError
                if item.get("check_strength") is not None and (type(item.get("check_strength")) is not str or item.get("check_strength") not in {"structure", "deterministic", "semantic"}):
                    raise ValueError
                if type(item.get("termination_reason")) is not str or item.get("termination_reason") not in {"answer_released", "clarification_released", "unknown"}:
                    raise ValueError
                if type(item.get("upgraded_from_simple")) is not bool:
                    raise ValueError
                projected.update({name: item.get(name) for name in allowed[event]})
                for name in ("solver_turns_started", "model_requests_started", "tool_calls_started", "verification_turns_started", "revision_count", "charged_tokens"):
                    value = projected.get(name)
                    if value is not None and (type(value) is not int or value < 0):
                        raise ValueError
                if projected.get("usage_estimated") is not None and type(projected["usage_estimated"]) is not bool:
                    raise ValueError
            records.append(projected)
        except (KeyError, ValueError, TypeError, AttributeError):
            bad_extra += 1
        if len(records) > 128 * 8:
            safe["scan_status"] = "truncated"
            records = records[:128 * 8]
            break
    safe["matches"] = len(records)
    safe["bad_lines"] = safe["bad_lines"] + bad_extra
    safe["records"] = records
    return safe


def _windows_job_for_process(process: subprocess.Popen[bytes]):
    """Put the owned CLI in a kill-on-close job so inherited-pipe children are owned too."""
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.CreateJobObjectW.argtypes = [wintypes.HANDLE, wintypes.LPCWSTR]
    kernel32.CreateJobObjectW.restype = wintypes.HANDLE
    kernel32.SetInformationJobObject.argtypes = [wintypes.HANDLE, wintypes.INT, ctypes.c_void_p, wintypes.DWORD]
    kernel32.SetInformationJobObject.restype = wintypes.BOOL
    kernel32.AssignProcessToJobObject.argtypes = [wintypes.HANDLE, wintypes.HANDLE]
    kernel32.AssignProcessToJobObject.restype = wintypes.BOOL
    kernel32.CloseHandle.argtypes = [wintypes.HANDLE]
    kernel32.CloseHandle.restype = wintypes.BOOL
    job = kernel32.CreateJobObjectW(None, None)
    if not job:
        raise OSError(ctypes.get_last_error(), "CreateJobObjectW failed")

    class BasicLimitInformation(ctypes.Structure):
        _fields_ = [
            ("PerProcessUserTimeLimit", ctypes.c_longlong),
            ("PerJobUserTimeLimit", ctypes.c_longlong),
            ("LimitFlags", wintypes.DWORD),
            ("MinimumWorkingSetSize", ctypes.c_size_t),
            ("MaximumWorkingSetSize", ctypes.c_size_t),
            ("ActiveProcessLimit", wintypes.DWORD),
            ("Affinity", ctypes.c_size_t),
            ("PriorityClass", wintypes.DWORD),
            ("SchedulingClass", wintypes.DWORD),
        ]

    class IoCounters(ctypes.Structure):
        _fields_ = [(name, ctypes.c_ulonglong) for name in (
            "ReadOperationCount", "WriteOperationCount", "OtherOperationCount",
            "ReadTransferCount", "WriteTransferCount", "OtherTransferCount",
        )]

    class ExtendedLimitInformation(ctypes.Structure):
        _fields_ = [
            ("BasicLimitInformation", BasicLimitInformation),
            ("IoInfo", IoCounters),
            ("ProcessMemoryLimit", ctypes.c_size_t),
            ("JobMemoryLimit", ctypes.c_size_t),
            ("PeakProcessMemoryUsed", ctypes.c_size_t),
            ("PeakJobMemoryUsed", ctypes.c_size_t),
        ]

    limits = ExtendedLimitInformation()
    limits.BasicLimitInformation.LimitFlags = 0x00002000  # JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
    if not kernel32.SetInformationJobObject(
        job, 9, ctypes.byref(limits), ctypes.sizeof(limits)
    ):
        error = ctypes.get_last_error()
        kernel32.CloseHandle(job)
        raise OSError(error, "SetInformationJobObject failed")
    if not kernel32.AssignProcessToJobObject(job, wintypes.HANDLE(process._handle)):
        error = ctypes.get_last_error()
        kernel32.CloseHandle(job)
        raise OSError(error, "AssignProcessToJobObject failed")
    return job


def _close_windows_job(job) -> None:
    if job:
        kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        kernel32.CloseHandle.argtypes = [wintypes.HANDLE]
        kernel32.CloseHandle.restype = wintypes.BOOL
        kernel32.CloseHandle(job)


def _windows_pipe_available(stream) -> int | None:
    """Return available bytes, or None when all writers have closed."""
    import msvcrt

    available = wintypes.DWORD()
    handle = wintypes.HANDLE(msvcrt.get_osfhandle(stream.fileno()))
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.PeekNamedPipe.argtypes = [
        wintypes.HANDLE, ctypes.c_void_p, wintypes.DWORD,
        ctypes.c_void_p, ctypes.POINTER(wintypes.DWORD), ctypes.c_void_p,
    ]
    kernel32.PeekNamedPipe.restype = wintypes.BOOL
    if kernel32.PeekNamedPipe(handle, None, 0, None, ctypes.byref(available), None):
        return int(available.value)
    error = ctypes.get_last_error()
    if error in {109, 232}:  # ERROR_BROKEN_PIPE / ERROR_NO_DATA
        return None
    raise OSError(error, "PeekNamedPipe failed")


def _terminate_owned_process(process, job) -> None:
    # Closing our Windows job kills all descendants, even if the direct parent
    # already exited while a child still owns the inherited stdout handle.
    if os.name == "nt":
        _close_windows_job(job)
    else:
        pid = getattr(process, "pid", None)
        if pid is not None:
            try:
                os.killpg(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
    if process.poll() is None:
        try:
            process.kill()
        except OSError:
            pass


def _bounded_compose_output(command: list[str]) -> tuple[int, bytes]:
    """Bound process, pipe-drain, and cleanup time using one monotonic deadline."""
    deadline = time.monotonic() + TIMEOUT_SECONDS
    creationflags = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0) if os.name == "nt" else 0
    process = subprocess.Popen(
        command, cwd=Path(__file__).resolve().parents[1],
        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, bufsize=0,
        start_new_session=os.name != "nt", creationflags=creationflags,
    )
    if process.stdout is None:
        process.kill()
        raise ValueError("bounded output unavailable")

    output = bytearray()
    job = None
    selector = None
    try:
        stdout_fd = process.stdout.fileno()
    except (AttributeError, OSError, ValueError):
        stdout_fd = None
    use_real_pipe = stdout_fd is not None
    try:
        if os.name == "nt" and use_real_pipe:
            job = _windows_job_for_process(process)
        elif os.name != "nt" and use_real_pipe:
            selector = selectors.DefaultSelector()
            selector.register(stdout_fd, selectors.EVENT_READ)

        eof = False
        while not (eof and process.poll() is not None):
            remaining_time = deadline - time.monotonic()
            if remaining_time <= 0:
                raise subprocess.TimeoutExpired(command, TIMEOUT_SECONDS)

            if not use_real_pipe:
                # Small in-memory fakes used by unit tests; production Popen
                # streams always take the non-blocking OS-pipe path below.
                chunk = process.stdout.read(MAX_OUTPUT_BYTES + 1)
                if len(chunk) > MAX_OUTPUT_BYTES:
                    raise ValueError("bounded output unavailable")
                output.extend(chunk)
                eof = True
                continue

            if os.name == "nt":
                available = _windows_pipe_available(process.stdout)
                if available is None:
                    eof = True
                    continue
                if available == 0:
                    time.sleep(min(0.01, remaining_time))
                    continue
                chunk = os.read(stdout_fd, min(available, 65536, MAX_OUTPUT_BYTES + 1 - len(output)))
            else:
                ready = selector.select(timeout=min(0.05, remaining_time))
                if not ready:
                    continue
                chunk = os.read(stdout_fd, min(65536, MAX_OUTPUT_BYTES + 1 - len(output)))
                if not chunk:
                    eof = True
                    continue

            if len(output) + len(chunk) > MAX_OUTPUT_BYTES:
                raise ValueError("bounded output unavailable")
            output.extend(chunk)

        return_code = process.poll()
        return return_code if return_code is not None else 0, bytes(output)
    except (OSError, ValueError, subprocess.TimeoutExpired):
        _terminate_owned_process(process, job)
        job = None
        # Reap only the direct process; never wait beyond the shared deadline.
        if process.poll() is None:
            try:
                process.wait(timeout=max(0, deadline - time.monotonic()))
            except subprocess.TimeoutExpired:
                pass
        raise
    finally:
        if selector is not None:
            selector.close()
        if process.stdout is not None:
            process.stdout.close()
        if job is not None:
            _close_windows_job(job)


def _print_result(safe: dict[str, object], output_format: str) -> bool:
    """Keep JSON automation stable; the optional human view is bounded too."""
    if output_format == "json":
        print(json.dumps(safe, ensure_ascii=False, separators=(",", ":")))
        return False
    formatter_path = Path(__file__).resolve().parents[1] / "starway-agent/core/diagnostic_display.py"
    try:
        spec = importlib.util.spec_from_file_location("starway_diagnostic_display", formatter_path)
        if spec is None or spec.loader is None:
            raise ValueError
        display = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(display)
    except (OSError, ImportError, ValueError):
        print("日志排版组件不可用；请使用默认 JSON 模式")
        return True
    labels = {"complete_scan": "扫描完整", "truncated": "扫描被截断", "unavailable": "日志不可用"}
    heading = f"{labels.get(safe.get('scan_status'), '状态未知')} | 记录 {safe.get('matches', 0)} 条 | 坏行 {safe.get('bad_lines', 0)} 条 | 时间：北京时间 (+08:00)"
    if safe.get("ambiguous") is True:
        heading += "\n注意：存在重复序号，不应按单次执行推断记录"
    chunks = [heading]
    used = len((heading + "\n").encode("utf-8"))
    notice = "\n展示达到字节上限，剩余记录未显示；可按请求编号缩小查询\n"
    for record in safe.get("records", []):
        rendered = display.render_event(record)
        size = len((rendered + "\n").encode("utf-8"))
        if used + size + len(notice.encode("utf-8")) > MAX_OUTPUT_BYTES:
            print("\n".join(chunks) + notice, end="")
            return True
        chunks.append(rendered)
        used += size
    if safe.get("matches") == 0:
        chunks.append("没有匹配记录；不代表没有模型调用")
    print("\n".join(chunks))
    return False


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--run-id")
    parser.add_argument("--request-id")
    parser.add_argument("--format", choices=("json", "text"), default="json",
                        help="json 保留原结构；text 显示中文阶段和失败摘要")
    args = parser.parse_args(argv)
    try:
        run_id = _validated_uuid(args.run_id, "--run-id")
        request_id = _validated_uuid(args.request_id, "--request-id")
    except ValueError as exc:
        print(str(exc), file=sys.stderr)
        return 2
    if run_id is None and request_id is None:
        print("必须提供 --run-id 或 --request-id", file=sys.stderr)
        return 2

    command = [
        "docker", "compose", "exec", "-T", "runtime", "python", "-c",
        _CONTAINER_READER,
    ]
    if run_id is not None:
        command.extend(["--run-id", run_id])
    if request_id is not None:
        command.extend(["--request-id", request_id])
    try:
        return_code, output = _bounded_compose_output(command)
        if return_code != 0:
            _print_result({"scan_status": "unavailable", "matches": 0, "bad_lines": 0, "records": []}, args.format)
            return 2
        safe = _safe_result(
            json.loads(output.decode("utf-8")), run_id=run_id, request_id=request_id
        )
    except (OSError, subprocess.TimeoutExpired, ValueError, json.JSONDecodeError):
        _print_result({"scan_status": "unavailable", "matches": 0, "bad_lines": 0, "records": []}, args.format)
        return 2
    display_truncated = _print_result(safe, args.format)
    return 0 if safe["scan_status"] == "complete_scan" and not display_truncated else 2


if __name__ == "__main__":
    raise SystemExit(main())

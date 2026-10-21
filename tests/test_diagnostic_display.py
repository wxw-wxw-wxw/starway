"""Human console output must never replace structured facts or leak bodies."""
import io
import json
import logging
from pathlib import Path
import subprocess
import sys
from types import SimpleNamespace

import pytest

from core.diagnostic_display import render_event, render_json


def test_real_console_sinks_never_pollute_stdout_protocol():
    script = """
import json
from core.logger import logger
from services.answer_diagnostics import AnswerDiagnostics
logger.info('freeze_console_probe')
AnswerDiagnostics('11111111-1111-4111-8111-111111111111',
                  '22222222-2222-4222-8222-222222222222').record_stage(
                      'draft_generation', 'succeeded', attempt=1)
print(json.dumps({'protocol': 'ok'}))
"""
    result = subprocess.run(
        [sys.executable, "-c", script],
        cwd=Path(__file__).resolve().parents[1],
        capture_output=True, timeout=20,
    )
    assert result.returncode == 0
    assert json.loads(result.stdout) == {"protocol": "ok"}
    assert len(result.stdout.splitlines()) == 1
    assert b"freeze_console_probe" in result.stderr
    assert b"22222222" in result.stderr  # AnswerDiagnostics uses its own sink.


def failure_event():
    return {
        "timestamp": "2026-10-20T05:39:46.911688Z", "seq": 12,
        "request_id": "6d1ea638-9015-42a8-87cd-af9abc706ef2",
        "run_id": "28a63d53-6f7f-4885-bfe9-dac706a4285e",
        "elapsed_ms": 77065, "event": "dual_path_failure",
        "failure_code": "model_output_truncated", "last_model_role": "solver",
        "last_model_stage": "revising", "last_model_status": "failed",
        "last_observed_role": "solver", "last_observed_stage": "revising",
        "last_observed_status": "failed", "attempt_records_available": True,
        "attempt_records_count": 1, "attempts_truncated": False, "truncated": False,
        "attempts": [{"role": "solver", "attempt_kind": "original",
                      "finish_label": "length", "duration_ms": 25604,
                      "charged_tokens": 10883, "charge_source": "provider_total",
                      "is_estimated": False}],
    }


def test_failure_is_readable_and_separates_time_tokens_and_scope():
    text = render_event(failure_event())
    for expected in ("13:39:46+08:00", "运行 28a63d53", "模型输出被截断",
                     "model_output_truncated", "求解器/修正", "77.06秒",
                     "25.60秒", "10,883 token", "仅本次失败操作", "非整轮总量/账单",
                     "run_id=28a63d53-6f7f-4885-bfe9-dac706a4285e"):
        assert expected in text
    assert '"schema_version"' not in text


def test_generic_tool_step_does_not_replace_model_observation():
    event = failure_event()
    event.update(last_observed_role="checker", last_observed_stage="calculating")
    text = render_event(event)
    assert "最后模型观察：求解器/修正" in text
    assert "最后通用步骤：核查器/计算工具" in text


def test_checker_ended_does_not_claim_approval():
    text = render_event(dict(failure_event(), event="dual_path_stage", role="checker",
                             stage="checking", status="succeeded"))
    assert "阶段结束（不代表核查通过）" in text
    assert "核查通过" not in text.replace("不代表核查通过", "")


def test_prepared_and_generation_end_are_not_database_completion():
    event = failure_event()
    text = render_event(dict(event, event="dual_path_result_prepared", execution_path="agent"))
    assert "不代表 Go 已提交或终帧已送达" in text
    assert "非事务完成证明" in render_event(dict(event, event="generation_end", status="finished"))


def test_known_zero_unknown_and_estimate_remain_distinct():
    event = failure_event()
    event["attempts"][0].update(charged_tokens=0, charge_source="conservative")
    assert "结算 0 token（保守估算" in render_event(event)
    event["attempts"][0]["charged_tokens"] = None
    assert "结算 未知 token" in render_event(event)
    event.update(attempt_records_available=False, attempt_records_count=None, attempts=[])
    assert "不是零调用" in render_event(event)


def test_event_and_attempt_truncation_are_explicit():
    event = failure_event()
    event["truncated"] = True
    assert "诊断记录有截断" in render_event(event)


@pytest.mark.parametrize("value", ["SYNTHETIC_PRIVATE\nFAKE_ERROR", {}, [], True])
def test_unknown_values_and_extra_fields_are_never_echoed(value):
    event = failure_event()
    event.update(failure_code=value, last_model_role=value, run_id=value,
                 request_id=value, question="SYNTHETIC_PRIVATE", model="SYNTHETIC_PRIVATE")
    event["attempts"][0].update(finish_label=value, role=value, charge_source=value)
    assert "SYNTHETIC_PRIVATE" not in render_event(event)


@pytest.mark.parametrize("raw", ["not JSON", "[]", '{"event":', "x" * 8193, "\ud800"])
def test_malformed_or_oversized_display_input_is_bounded(raw):
    assert "请查结构化日志" in render_json(raw)


def test_answer_real_handlers_keep_file_json_and_show_readable_console(tmp_path):
    from services.answer_diagnostics import AnswerDiagnostics, _ReadableDiagnosticFormatter, _SafeRotatingFileHandler, _SafeStreamHandler

    target = tmp_path / "answer_diagnostic.jsonl"
    console = io.StringIO()
    log = logging.Logger("readability-real-handlers")
    file_handler = _SafeRotatingFileHandler(target, maxBytes=8192, backupCount=1, encoding="utf-8")
    file_handler.setFormatter(logging.Formatter("%(message)s"))
    console_handler = _SafeStreamHandler(console)
    console_handler.setFormatter(_ReadableDiagnosticFormatter())
    log.addHandler(file_handler)
    log.addHandler(console_handler)
    request = failure_event()
    diagnostics = AnswerDiagnostics(request["request_id"], request["run_id"], dual_path=True)
    diagnostics._logger = log
    try:
        diagnostics.record_dual_path_stage(SimpleNamespace(sequence=1, role="checker", stage="checking", status="succeeded", action=None, duration_ms=None))
        file_handler.flush()
        raw = target.read_text(encoding="utf-8")
        [record] = [json.loads(line) for line in raw.splitlines()]
        assert record["role"] == "checker" and record["status"] == "succeeded"
        assert record["request_id"] == request["request_id"]
        assert "不代表核查通过" in console.getvalue()
        assert '"event":' not in console.getvalue()
        assert "不代表核查通过" not in raw
    finally:
        log.removeHandler(file_handler)
        log.removeHandler(console_handler)
        file_handler.close()
        console_handler.close()
        target.chmod(0o666)


def test_actual_loguru_console_format_leaves_vision_message_intact():
    from core.logger import console_format, logger

    human, raw = io.StringIO(), io.StringIO()
    human_id = logger.add(human, format=console_format, colorize=False, diagnose=False, backtrace=False)
    raw_id = logger.add(raw, format="{message}", colorize=False, diagnose=False, backtrace=False)
    try:
        payload = dict(failure_event(), event="candidate_reused", stage="reuse")
        message = "vision_diagnostic " + json.dumps(payload)
        logger.info(message)
        assert "复用已验证的读图结果" in human.getvalue()
        assert '"request_id"' not in human.getvalue()
        assert raw.getvalue().strip() == message
    finally:
        logger.remove(human_id)
        logger.remove(raw_id)

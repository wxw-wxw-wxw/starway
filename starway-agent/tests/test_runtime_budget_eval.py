"""Joined offline probes for the runtime budget and failure-handling eval."""

import asyncio
import json
from uuid import UUID

import pytest

from agent.dual_path.budget import RunBudgetError, RunBudgetLimits, VerificationReserve
from agent.dual_path.usage import ModelTokenEstimate
from services.runtime_executor import RuntimeWorkflowExecutor
from services.runtime_stream_service import RuntimeStreamService
from tests.test_dual_path_model_client import (
    _Harness as ClientHarness,
    _budget as client_budget,
    _complete,
    _response as client_response,
    _scripted as client_scripted,
    _snapshot,
    _timeout_error,
)
from tests.test_dual_path_simple_workflow import (
    _budget,
    _candidate_payload,
    _harness,
    _json,
    _response,
    _run,
    _scripted,
    _usage,
    _workflow,
)
from tests.test_runtime_dual_path_integration import RUN_UUID, _collect, _dependencies, _request, _simple_binding


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("probe", "limit", "protected", "reported", "finish_reason", "internal_code", "sends", "charged"),
    [
        ("B01-input", 499, 0, 15, "stop", "token_limit_reached", 0, 0),
        ("B01-checker-reserve", 120_000, 119_501, 15, "stop", "verification_reserve_protected", 0, 0),
        ("B02", 10_000, 0, 15_000, "stop", "token_overdrawn", 1, 15_000),
        ("B05", 120_000, 0, 15, "length", "model_output_truncated", 1, 15),
    ],
)
async def test_sdk_to_stream_failure_contains_no_answer(
    probe, limit, protected, reported, finish_reason, internal_code, sends, charged,
):
    budget = _budget(limits=RunBudgetLimits(max_total_tokens=limit), reserve=VerificationReserve(0, 0, protected))
    response = _response(
        content=_json(_candidate_payload(content="本段正文不应发布")),
        finish_reason=finish_reason,
        usage=_usage(total_tokens=reported),
    )
    harness = _harness(_scripted(response), budget=budget, run_id=UUID(RUN_UUID))
    observed_codes = []

    async def runner(_request, _recorder, _vision):
        try:
            return await _run(_workflow(harness, mode="concise"))
        except Exception as error:
            observed_codes.append(error.code)
            raise

    service = RuntimeStreamService(RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=_simple_binding(harness))))
    events = await _collect(service, _request())
    snapshot = budget.snapshot()
    sends_seen = sum(len(sdk.requests) for sdk in harness.sdks.values())

    assert observed_codes == [internal_code]
    assert sends_seen == snapshot.model_requests_started == sends
    assert snapshot.charged_tokens == charged
    assert snapshot.model_requests_reserved == snapshot.in_flight_tokens == 0
    assert events[-1]["type"] == "error"
    assert not any(event["type"] in {"delta", "completed"} for event in events)
    assert "本段正文不应发布" not in json.dumps(events, ensure_ascii=False)
    if probe == "B05":
        assert events[-1]["code"] == "model_output_truncated"
        assert events[-1]["retryable"] is True
    print(json.dumps({"probe": probe, "sdk_sends": sends_seen, "charged": snapshot.charged_tokens,
                      "internal_code": observed_codes[0], "stream_code": events[-1]["code"], "answers": 0}))


@pytest.mark.asyncio
async def test_retry_and_format_repair_share_protected_request_slot():
    budget = client_budget(limits=RunBudgetLimits(max_model_requests=3))
    harness = ClientHarness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": client_scripted(_timeout_error(), client_response("not json"), client_response())},
    )
    with pytest.raises(RunBudgetError) as failure:
        await _complete(harness)

    assert failure.value.code == "verification_reserve_protected"
    snapshot = budget.snapshot()
    assert len(harness.requests()) == snapshot.model_requests_started == 2
    assert snapshot.model_requests_reserved == snapshot.in_flight_tokens == 0
    assert snapshot.charged_tokens == 6_016 + 15
    print(json.dumps({"probe": "B04-format-repair-blocked", "sdk_sends": 2,
                      "charged": snapshot.charged_tokens, "internal_code": failure.value.code}))


@pytest.mark.asyncio
async def test_cancellation_before_send_releases_reserved_request():
    harness = _harness(run_id=UUID(RUN_UUID))
    reserved = asyncio.Event()
    events = []

    async def runner(_request, _recorder, _vision):
        harness.budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=500),
        )
        reserved.set()
        await asyncio.Future()
        raise AssertionError("cancelled runner must not resume")

    service = RuntimeStreamService(RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=_simple_binding(harness))))

    async def consume():
        async for line in service.stream(_request()):
            events.append(json.loads(line))

    task = asyncio.create_task(consume())
    try:
        await asyncio.wait_for(reserved.wait(), timeout=2.0)
        assert harness.budget.snapshot().model_requests_reserved == 1
    finally:
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await task

    snapshot = harness.budget.snapshot()
    assert snapshot.model_requests_reserved == snapshot.model_requests_started == snapshot.charged_tokens == 0
    assert snapshot.in_flight_tokens == 0 and snapshot.closed_reason == "closed"
    assert not any(sdk.requests for sdk in harness.sdks.values())
    assert not any(event["type"] in {"completed", "delta"} for event in events)
    print(json.dumps({"probe": "B06-before-send-cancel", "sdk_sends": 0, "charged": 0,
                      "reserved_after_cancel": 0, "answers": 0}))

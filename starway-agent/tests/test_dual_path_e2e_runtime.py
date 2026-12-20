"""Unit tests for the Task 17 local SDK-boundary runtime harness."""

from __future__ import annotations

import json
import threading
import time
from types import SimpleNamespace
from http.server import ThreadingHTTPServer
from urllib.request import Request, urlopen

import pytest

from tests.dual_path_e2e_runtime import ScriptedModelState, build_model_handler


@pytest.mark.parametrize("revisions", [0, 1, 2, 3])
def test_revision_script_produces_exact_business_decisions(revisions: int) -> None:
    from tests.dual_path_e2e_runtime import _scripted_content

    state = ScriptedModelState()
    state.configure("semantic", {"revision_count": revisions})
    decisions = []
    for _ in range(min(revisions + 1, 3)):
        for role in ("solver", "checker"):
            index, failed, observe, variant, clarification, _ = state.record(
                "semantic", role, "scripted", 2, 0, []
            )
            assert not failed
            content = json.loads(_scripted_content(role, [], observe, None, variant, clarification))
            if role == "checker":
                decisions.append(content["verification"]["decision"])
            state.finish_response(index, status=200, write_completed=True)
    expected = ["revision_required"] * min(revisions, 3)
    if revisions < 3:
        expected.append("approved")
    assert decisions == expected


def test_checker_503_after_two_revisions_has_four_physical_attempts() -> None:
    state = ScriptedModelState()
    state.configure("technical", {"revision_count": 2, "fail_role": "checker", "fail_after": 2, "fail_count": 8})
    for role in ("solver", "checker", "solver", "checker", "solver", "checker", "checker"):
        index, failed, *_ = state.record("technical", role, "scripted", 2, 0, [])
        state.finish_response(index, status=503 if failed else 200, write_completed=True)
    checker_calls = [call for call in state.snapshot()["calls"] if call["role"] == "checker"]
    assert [call["response_status"] for call in checker_calls] == [200, 200, 503, 503]


@pytest.mark.parametrize("status", ["sufficient", "needs_clarification", "needs_reupload"])
def test_vision_scripts_validate_against_real_three_state_contract(status: str) -> None:
    from contracts.agent_runtime import AgentRuntimeVisionAnalysis
    from tests.dual_path_e2e_runtime import _scripted_content

    image_id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
    state = ScriptedModelState()
    state.configure("vision", {"vision_status": status})
    _, failed, _, variant, *_ = state.record("vision", "vision_initial", "scripted", 2, 1, [])
    assert not failed and variant == status
    analysis = AgentRuntimeVisionAnalysis.model_validate_json(
        _scripted_content("vision_initial", [image_id], variant=variant)
    )
    assert analysis.status == status


@pytest.mark.parametrize("status", ["sufficient", "needs_clarification", "needs_reupload"])
def test_multi_image_script_preserves_order_and_validates(status: str) -> None:
    from contracts.agent_runtime import AgentRuntimeVisionAnalysis
    from tests.dual_path_e2e_runtime import _scripted_content

    ids = ["bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"]
    analysis = AgentRuntimeVisionAnalysis.model_validate_json(
        _scripted_content("vision_initial", ids, variant=status)
    )
    assert analysis.status == status
    assert [image.id for image in analysis.images] == ids
    assert [image.ordinal for image in analysis.images] == [1, 2]


def test_sdk_image_hash_observation_preserves_order_without_storing_images() -> None:
    import base64
    import hashlib
    from tests.dual_path_e2e_runtime import _sdk_image_sha256s

    data = (b"synthetic-image-B-private-body", b"synthetic-image-A-private-body")
    parts = [
        {"type": "image_url", "image_url": {"url": "data:image/png;base64," + base64.b64encode(item).decode()}}
        for item in data
    ]
    messages = [{"role": "user", "content": [{"type": "text", "text": "TASK17_CASE=hash-only"}, *parts]}]
    expected = tuple(hashlib.sha256(item).hexdigest() for item in data)
    assert _sdk_image_sha256s(messages) == expected
    assert _sdk_image_sha256s([{"role": "user", "content": list(reversed(parts))}]) == tuple(reversed(expected))
    assert _sdk_image_sha256s([{"role": "user", "content": [
        {"type": "image_url", "image_url": {"url": "https://invalid.test/no-download"}},
    ]}]) is None
    assert _sdk_image_sha256s([{"role": "user", "content": [
        {"type": "image_url", "image_url": {"url": "data:image/png;base64,INVALID!"}},
    ]}]) is None
    state = ScriptedModelState()
    state.record("hash-only", "vision_initial", "scripted", 1, 2, messages)
    snapshot = state.snapshot()
    assert snapshot["calls"][0]["image_sha256s"] == expected
    safe_json = json.dumps(snapshot)
    assert "data:image" not in safe_json
    for item in data:
        assert item.decode() not in safe_json
        assert base64.b64encode(item).decode() not in safe_json


def test_request_image_facts_are_an_independent_safe_snapshot() -> None:
    from tests.dual_path_e2e_runtime import _request_image_facts

    first = SimpleNamespace(id="image-B", ordinal=1, sha256="b" * 64)
    second = SimpleNamespace(id="image-A", ordinal=2, sha256="a" * 64)
    request = SimpleNamespace(
        run_id="current-run", images=[first, second],
        message=SimpleNamespace(id="current-message", content="synthetic-private-answer"),
        continuation_context=SimpleNamespace(
            source_run_id="source-run", source_message_id="source-message",
            answer_content="synthetic-private-answer",
        ),
    )
    facts = _request_image_facts(request)
    assert facts["message_id"] == "current-message"
    assert facts["source_message_id"] == "source-message"
    assert facts["source_run_id"] == "source-run"
    assert facts["answer_matches_message"] is True
    assert facts["image_ids"] == ("image-B", "image-A")
    assert facts["image_ordinals"] == (1, 2)
    assert facts["image_sha256s"] == ("b" * 64, "a" * 64)
    assert "synthetic-private-answer" not in json.dumps(facts)
    first.id = "mutated"
    request.images.reverse()
    request.message.id = "mutated-message"
    assert facts["image_ids"] == ("image-B", "image-A")
    assert facts["message_id"] == "current-message"


def test_historical_markers_do_not_count_the_current_question_as_retained_source() -> None:
    from tests.dual_path_e2e_runtime import _historical_marker_count, _historical_assistant_marker

    marker = "TASK17_ORIGINAL_SOURCE="
    current = {"role": "user", "content": marker + "duplicated-current"}
    assert _historical_marker_count([current], marker) == 0
    messages = [
        {"role": "user", "content": marker + "real-history"},
        {"role": "assistant", "content": "TASK17_PREVIOUS_ANSWER=history"},
        current,
    ]
    assert _historical_marker_count(messages, marker) == 1
    assert _historical_assistant_marker(messages, "TASK17_PREVIOUS_ANSWER=")
    assert not _historical_assistant_marker([current], "TASK17_PREVIOUS_ANSWER=")


def test_upgrade_diagnostics_are_observed_in_system_material_not_user_json() -> None:
    from tests.dual_path_e2e_runtime import _has_upgrade_mismatch_diagnostics

    material = (
        "【显式资料】\n"
        "1. 来源：upgrade_calculation_diagnostics（版本：未提供）\n"
        "【升级前计算诊断；本次计算未通过，仅供诊断，不是事实证据】\n"
        "1. simplify：1+1 → 未通过（声明与实际结果不一致）\n"
    )
    messages = [
        {"role": "system", "content": material},
        {"role": "user", "content": "TASK17_CASE=upgrade 计算 1+1。"},
    ]
    assert _has_upgrade_mismatch_diagnostics(messages)
    state = ScriptedModelState()
    state.record("upgrade", "solver", "scripted", 2, 0, messages)
    assert state.snapshot()["calls"][0]["has_upgrade_mismatch_diagnostics"] is True
    # Raw matched=false is not the production SDK contract for failed upgrades.
    assert not _has_upgrade_mismatch_diagnostics(
        [{"role": "user", "content": '{"matched":false}'}]
    )
    assert not _has_upgrade_mismatch_diagnostics(
        [{"role": "user", "content": material}]
    )
    assert not _has_upgrade_mismatch_diagnostics(
        [{"role": "system", "content": material.replace("1+1", "2+2")}]
    )
    assert not _has_upgrade_mismatch_diagnostics(
        [{"role": "system", "content": material.replace("不是事实证据", "事实证据")}]
    )
    unrelated = material.replace("upgrade_calculation_diagnostics", "unrelated")
    source_only = "1. 来源：upgrade_calculation_diagnostics（版本：未提供）\n"
    assert not _has_upgrade_mismatch_diagnostics([
        {"role": "system", "content": source_only + "2. 来源：unrelated（版本：未提供）\n" + unrelated}
    ])


def test_session_facts_observe_real_ledger_without_serializing_request_or_result() -> None:
    from agent.dual_path.budget import RunBudget
    from tests.dual_path_e2e_runtime import _session_facts

    budget = RunBudget(deadline=time.monotonic() + 10)
    budget.close()
    session = SimpleNamespace(
        budget=budget, run_id="safe-run", state=SimpleNamespace(value="closed"),
        active_owned_tasks=0, call_records=(), request="PRIVATE-REQUEST", result="PRIVATE-RESULT",
    )
    facts = _session_facts(session)
    assert facts["closed_reason"] == "closed"
    assert facts["in_flight_tokens"] == facts["model_requests_started"] == 0
    assert "PRIVATE" not in repr(facts)


@pytest.mark.parametrize("options", [{"usage_total": True}, {"usage_total": -1}, {"vision_status": "bad"}, {"answer_marker": "secret\nvalue"}])
def test_new_script_controls_reject_invalid_values_before_registration(options: dict) -> None:
    state = ScriptedModelState()
    with pytest.raises(ValueError):
        state.configure("invalid", options)
    assert state.snapshot()["configured_cases"] == 0


def test_scripted_model_endpoint_counts_physical_solver_and_checker_calls() -> None:
    state = ScriptedModelState()
    server = ThreadingHTTPServer(("127.0.0.1", 0), build_model_handler(state))
    worker = threading.Thread(target=server.serve_forever, daemon=True)
    worker.start()
    try:
        for role_text, expected_role in (
            ("完整智能体循环", "solver"),
            ("独立核查者", "checker"),
        ):
            payload = json.dumps(
                {
                    "model": "deepseek-flash",
                    "messages": [
                        {"role": "system", "content": role_text},
                        {"role": "user", "content": "合成题目"},
                    ],
                }
            ).encode()
            request = Request(
                f"http://127.0.0.1:{server.server_port}/v1/chat/completions",
                data=payload,
                headers={"Content-Type": "application/json"},
                method="POST",
            )
            with urlopen(request, timeout=3) as response:
                result = json.loads(response.read())
            assert result["choices"][0]["finish_reason"] == "stop"
            assert result["usage"] == {
                "prompt_tokens": 80,
                "completion_tokens": 24,
                "total_tokens": 104,
            }
            expected_kind = (
                "submit_candidate" if expected_role == "solver" else "submit_verification"
            )
            content = json.loads(result["choices"][0]["message"]["content"])
            assert content["kind"] == expected_kind

        snapshot = state.snapshot()
        assert snapshot["by_role"] == {"solver": 1, "checker": 1}
        assert len(snapshot["calls"]) == 2
        assert all(call["message_count"] == 2 for call in snapshot["calls"])
    finally:
        server.shutdown()
        server.server_close()
        worker.join(timeout=2)


def test_scripted_model_failure_is_one_shot_and_counted_at_send_boundary() -> None:
    state = ScriptedModelState()
    state.configure("case-failure", {"fail_role": "solver"})
    server = ThreadingHTTPServer(("127.0.0.1", 0), build_model_handler(state))
    worker = threading.Thread(target=server.serve_forever, daemon=True)
    worker.start()
    try:
        payload = json.dumps(
            {
                "model": "deepseek-flash",
            "messages": [
                {"role": "system", "content": "完整智能体循环"},
                {"role": "user", "content": "TASK17_CASE=case-failure synthetic"},
            ],
            }
        ).encode()
        request = Request(
            f"http://127.0.0.1:{server.server_port}/v1/chat/completions",
            data=payload,
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        try:
            urlopen(request, timeout=3)
        except Exception as exc:  # urllib exposes HTTP 503 as HTTPError.
            assert getattr(exc, "code", None) == 503
        else:
            raise AssertionError("the scripted first solver attempt must fail")
        response_deadline = time.monotonic() + 2
        first_snapshot = state.snapshot()
        while first_snapshot["calls"][0]["response_status"] is None and time.monotonic() < response_deadline:
            time.sleep(0.005)
            first_snapshot = state.snapshot()
        assert first_snapshot["by_role"] == {"solver": 1}
        assert first_snapshot["calls"][0]["response_planned_status"] == 503
        assert first_snapshot["calls"][0]["response_status"] == 503
        assert first_snapshot["calls"][0]["response_write_completed"] is True

        retry = Request(
            f"http://127.0.0.1:{server.server_port}/v1/chat/completions",
            data=payload,
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        with urlopen(retry, timeout=3) as response:
            result = json.loads(response.read())
        assert json.loads(result["choices"][0]["message"]["content"])["kind"] == "submit_candidate"
        retry_snapshot = state.snapshot()
        assert retry_snapshot["by_role"] == {"solver": 2}
        assert [call["response_status"] for call in retry_snapshot["calls"]] == [503, 200]
        assert all(call["response_write_completed"] is True for call in retry_snapshot["calls"])
    finally:
        server.shutdown()
        server.server_close()
        worker.join(timeout=2)


def test_scripted_image_observation_records_counts_without_retaining_image_data() -> None:
    state = ScriptedModelState()
    state.configure("case-observe", {"observe": True})
    server = ThreadingHTTPServer(("127.0.0.1", 0), build_model_handler(state))
    worker = threading.Thread(target=server.serve_forever, daemon=True)
    worker.start()
    marker = "synthetic-private-image-bytes"
    image_id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
    try:
        solver_payload = json.dumps(
            {
                "model": "deepseek-flash",
                "messages": [
                    {"role": "system", "content": "完整智能体循环"},
                    {
                        "role": "user",
                        "content": [
                            {"type": "text", "text": f"TASK17_CASE=case-observe 观察图片编号 {image_id}"},
                            {
                                "type": "image_url",
                                "image_url": {"url": f"data:image/png;base64,{marker}"},
                            },
                        ],
                    },
                ],
            }
        ).encode()
        request = Request(
            f"http://127.0.0.1:{server.server_port}/v1/chat/completions",
            data=solver_payload,
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        with urlopen(request, timeout=3) as response:
            result = json.loads(response.read())
        action = json.loads(result["choices"][0]["message"]["content"])
        assert action["kind"] == "call_tool"
        assert action["request"]["tool_name"] == "observe_image"
        assert action["request"]["arguments"]["image_ids"] == [image_id]

        snapshot = state.snapshot()
        assert snapshot["by_role"] == {"solver": 1}
        assert snapshot["calls"][0]["image_parts"] == 1
        assert marker not in repr(snapshot)
        assert image_id not in repr(snapshot)

        vision_payload = json.dumps(
            {
                "model": "deepseek-flash",
                "messages": [
                    {"role": "system", "content": "图片的转写与观察助手"},
                    {"role": "user", "content": f"图片编号 {image_id}"},
                ],
            }
        ).encode()
        vision_request = Request(
            f"http://127.0.0.1:{server.server_port}/v1/chat/completions",
            data=vision_payload,
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        with urlopen(vision_request, timeout=3) as response:
            vision_result = json.loads(response.read())
        analysis = json.loads(vision_result["choices"][0]["message"]["content"])
        assert analysis["images"][0]["id"] == image_id
        assert state.snapshot()["by_role"]["vision_initial"] == 1
    finally:
        server.shutdown()
        server.server_close()
        worker.join(timeout=2)


def test_parallel_cases_do_not_consume_each_others_fault_or_revision_state() -> None:
    state = ScriptedModelState()
    state.configure("case-a", {"fail_role": "solver"})
    state.configure("case-b", {"revision": True})
    server = ThreadingHTTPServer(("127.0.0.1", 0), build_model_handler(state))
    worker = threading.Thread(target=server.serve_forever, daemon=True)
    worker.start()

    def call(case_id: str, role_text: str) -> tuple[int, dict[str, object]]:
        payload = json.dumps(
            {
                "model": "deepseek-flash",
                "messages": [
                    {"role": "system", "content": role_text},
                    {"role": "user", "content": f"TASK17_CASE={case_id} synthetic"},
                ],
            }
        ).encode()
        request = Request(
            f"http://127.0.0.1:{server.server_port}/v1/chat/completions",
            data=payload,
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        try:
            with urlopen(request, timeout=3) as response:
                return response.status, json.loads(response.read())
        except Exception as exc:
            assert getattr(exc, "code", None) == 503
            return 503, {}

    try:
        barrier = threading.Barrier(3)
        results: dict[str, tuple[int, dict[str, object]]] = {}

        def run_case(case_id: str) -> None:
            barrier.wait(timeout=3)
            results[case_id] = call(case_id, "完整智能体循环")

        threads = [
            threading.Thread(target=run_case, args=(case_id,))
            for case_id in ("case-a", "case-b")
        ]
        for thread in threads:
            thread.start()
        barrier.wait(timeout=3)
        for thread in threads:
            thread.join(timeout=4)
            assert not thread.is_alive()

        assert results["case-a"][0] == 503
        assert results["case-b"][0] == 200
        candidate = json.loads(
            results["case-b"][1]["choices"][0]["message"]["content"]
        )
        assert candidate["candidate"]["content"] == "task17-unverified-candidate"
        snapshot = state.snapshot()
        calls = snapshot["calls"]
        assert [call["response_status"] for call in calls if call["case_id"] == "case-a"] == [503]
        assert [call["response_status"] for call in calls if call["case_id"] == "case-b"] == [200]
    finally:
        server.shutdown()
        server.server_close()
        worker.join(timeout=2)


def test_current_question_case_identity_ignores_history_pin_and_tool_markers() -> None:
    from tests.dual_path_e2e_runtime import _case_id_from_messages

    messages = [
        {"role": "system", "content": "Pin TASK17_CASE=pin-old"},
        {"role": "user", "content": "TASK17_CASE=history-old old question"},
        {"role": "assistant", "content": "tool result TASK17_CASE=tool-old"},
        {
            "role": "user",
            "content": "TASK17_CASE=historical-source continuation context "
            "TASK17_CASE=current-live latest answer",
        },
    ]
    assert _case_id_from_messages(messages) == "current-live"
    assert _case_id_from_messages(messages[:-1]) == "history-old"
    assert _case_id_from_messages(
        [
            {"role": "user", "content": "TASK17_CASE=history-old old question"},
            {"role": "user", "content": [{"type": "text", "text": "TASK17_CASE=current-multipart latest"}]},
        ]
    ) == "current-multipart"


def test_failed_response_does_not_consume_observation_or_revision_success_script() -> None:
    state = ScriptedModelState()
    state.configure(
        "case-failure-preserves-script",
        {"fail_role": "solver", "revision": True, "observe": True},
    )
    first = state.record(
        "case-failure-preserves-script", "solver", "deepseek-flash", 2, 0,
        [{"role": "system", "content": "完整智能体循环"}],
    )
    index, failed, observe, variant, _clarification, _omit_usage = first
    assert failed is True
    assert observe is True
    assert variant == "unverified_candidate"
    state.finish_response(index, status=503, write_completed=True)

    retry = state.record(
        "case-failure-preserves-script", "solver", "deepseek-flash", 2, 0,
        [{"role": "system", "content": "完整智能体循环"}],
    )
    retry_index, retry_failed, retry_observe, retry_variant, *_ = retry
    assert retry_failed is False
    assert retry_observe is True
    assert retry_variant == "unverified_candidate"
    state.finish_response(retry_index, status=200, write_completed=True)

    snapshot = state.snapshot()
    assert [call["response_planned_status"] for call in snapshot["calls"]] == [503, 200]
    assert [call["response_status"] for call in snapshot["calls"]] == [503, 200]
    assert [call["response_write_completed"] for call in snapshot["calls"]] == [True, True]
    control = state.controls["case-failure-preserves-script"]
    assert control["observe"] is False
    assert control["revision_stage"] == "revision_checker"


def test_redis_python_driver_target_parsing_rejects_overridden_database() -> None:
    import redis

    cases = (
        ("redis://127.0.0.1:6379/15", 15),
        ("redis://127.0.0.1:6379/0", 0),
        ("redis://127.0.0.1:6379/15?db=0", 0),
    )
    for url, expected_db in cases:
        client = redis.Redis.from_url(url)
        try:
            assert client.connection_pool.connection_kwargs["db"] == expected_db
        finally:
            client.close()

    for url in ("redis://127.0.0.1:6379/15?db=bad", "not-a-redis-url"):
        try:
            redis.Redis.from_url(url)
        except (TypeError, ValueError):
            pass
        else:
            raise AssertionError("invalid Redis URL did not fail driver parsing")


def test_blocked_case_release_does_not_block_or_release_another_case() -> None:
    state = ScriptedModelState()
    state.configure("case-blocked", {"block_role": "solver"})
    state.configure("case-independent", {})
    server = ThreadingHTTPServer(("127.0.0.1", 0), build_model_handler(state))
    worker = threading.Thread(target=server.serve_forever, daemon=True)
    worker.start()

    def call(case_id: str) -> int:
        payload = json.dumps(
            {
                "model": "deepseek-flash",
                "messages": [
                    {"role": "system", "content": "完整智能体循环"},
                    {"role": "user", "content": f"TASK17_CASE={case_id} synthetic"},
                ],
            }
        ).encode()
        request = Request(
            f"http://127.0.0.1:{server.server_port}/v1/chat/completions",
            data=payload,
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        with urlopen(request, timeout=5) as response:
            json.loads(response.read())
            return response.status

    try:
        blocked_result: list[int] = []
        blocked_thread = threading.Thread(
            target=lambda: blocked_result.append(call("case-blocked")), daemon=True
        )
        blocked_thread.start()
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            snapshot = state.snapshot()
            if snapshot["blocked_cases"].get("case-blocked") is True:
                break
            threading.Event().wait(0.01)
        assert state.snapshot()["blocked_cases"].get("case-blocked") is True
        assert call("case-independent") == 200
        assert not blocked_result
        state.release_case("case-blocked")
        blocked_thread.join(timeout=5)
        assert not blocked_thread.is_alive()
        assert blocked_result == [200]
        calls = state.snapshot()["calls"]
        assert [item["case_id"] for item in calls] == ["case-blocked", "case-independent"]
    finally:
        state.release_case("case-blocked")
        server.shutdown()
        server.server_close()
        worker.join(timeout=2)

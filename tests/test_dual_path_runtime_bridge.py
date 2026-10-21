"""任务 14：双路径领域释放 → Runtime 协议结果的薄桥接用例。

全部用**真实**领域运行取得释放结果（真实 RunBudget / ReadOnlyToolExecutor /
RunRoleModelClient 跑真实 SimpleWorkflow 与 RevisionController），验证：
真实运行身份核验、四分支映射、放行后改写正文不得发布、同类型人工对象不得冒充。
"""

from __future__ import annotations

import asyncio
import pathlib
import sys
from typing import Any
from uuid import UUID

import pytest

_TESTS_DIR = pathlib.Path(__file__).resolve().parent
if str(_TESTS_DIR) not in sys.path:
    sys.path.insert(0, str(_TESTS_DIR))

from agent.dual_path.revision_controller import (  # noqa: E402
    ControllerClarification,
    ControllerRelease,
)
from agent.dual_path.simple_workflow import (  # noqa: E402
    CheckedCandidateResult,
    ClarificationResult,
    SimpleReleaseBinding,
)
from agent.dual_path.types import AnswerCandidate, ClarificationRequest  # noqa: E402
from contracts.agent_runtime import AgentRuntimeRequest  # noqa: E402
from services.dual_path_runtime_bridge import (  # noqa: E402
    DualPathBridgeError,
    DualPathRunBinding,
    StepRecorder,
    build_main_result,
)

RUN_UUID = "c0ffee00-0000-4000-8000-0000000000bb"
MESSAGE = "c0ffee00-0000-4000-8000-0000000000aa"
USER = "c0ffee00-0000-4000-8000-0000000000cc"
CONV = "c0ffee00-0000-4000-8000-0000000000dd"


def _request(*, answer_mode: str = "concise", **overrides: Any) -> AgentRuntimeRequest:
    payload: dict[str, Any] = {
        "contract_version": "1.5",
        "request_id": "req-bridge-1",
        "run_id": RUN_UUID,
        "mode": "main",
        "execution_selection": "dual_path",
        "answer_mode": answer_mode,
        "user": {"id": USER, "role": "student"},
        "conversation": {
            "id": CONV,
            "subject": "math",
            "education_stage": "high",
        },
        "message": {"id": MESSAGE, "sequence_number": 1, "content": "1+1=?"},
        "context_policy": {
            "before_sequence": 1,
            "history_turn_limit": 3,
            "memory_enabled": False,
        },
        "anchor_message_id": None,
        "locale": "zh-CN",
        "deadline_at": "2999-01-01T00:00:00+00:00",
    }
    payload.update(overrides)
    return AgentRuntimeRequest.model_validate(payload)


# ---------------------------------------------------------------------------
# 真实领域运行：简化路径
# ---------------------------------------------------------------------------


def _simple_harness(content: str, *, mode: str = "concise", run_id: UUID | None = None):
    from test_dual_path_simple_workflow import (
        _candidate_payload,
        _harness,
        _json,
        _response,
        _scripted,
    )

    return _harness(
        _scripted(_response(content=_json(_candidate_payload(content=content)))),
        run_id=run_id or UUID(RUN_UUID),
    )


def _simple_clarification_harness():
    from test_dual_path_simple_workflow import (
        _clarification_payload,
        _harness,
        _json,
        _response,
        _scripted,
    )

    return _harness(
        _scripted(
            _response(content=_json(_clarification_payload(question="请补充单位。", missing=("单位",))))
        ),
        run_id=UUID(RUN_UUID),
    )


def _simple_binding(harness: object, *, mode: str = "concise") -> DualPathRunBinding:
    return DualPathRunBinding(
        run_id=harness.run_id,  # type: ignore[attr-defined]
        answer_mode=mode,
        budget=harness.budget,  # type: ignore[attr-defined]
        executor=harness.executor,  # type: ignore[attr-defined]
    )


async def _run_simple(harness: object, *, mode: str = "concise"):
    from test_dual_path_simple_workflow import _run, _workflow

    return await _run(_workflow(harness, mode=mode))


# ---------------------------------------------------------------------------
# 真实领域运行：控制器
# ---------------------------------------------------------------------------


def _controller_harness(*, checker_handler, solver_content: str = "结论：2+2=4。"):
    from test_dual_path_revision_controller import (
        _candidate_payload,
        _harness,
        _json,
        _response,
        _scripted,
    )

    return _harness(
        _scripted(_response(content=_json(_candidate_payload(content=solver_content)))),
        checker_handler=checker_handler,
        run_id=UUID(RUN_UUID),
    )


async def _run_controller(harness: object):
    from test_dual_path_revision_controller import _controller, _loop, _run

    loop = _loop(harness)
    return await _run(_controller(harness, loop))


def _controller_binding(harness: object, *, mode: str = "auto") -> DualPathRunBinding:
    return DualPathRunBinding(
        run_id=harness.run_id,  # type: ignore[attr-defined]
        answer_mode=mode,
        budget=harness.budget,  # type: ignore[attr-defined]
        executor=harness.executor,  # type: ignore[attr-defined]
    )


# ---------------------------------------------------------------------------
# 四分支：真实释放映射
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_real_simple_answer_maps_to_simple_workflow() -> None:
    harness = _simple_harness("简化答案：2")
    result = await _run_simple(harness)
    assert isinstance(result, CheckedCandidateResult)

    output = build_main_result(
        request=_request(answer_mode="concise"),
        result=result,
        binding=_simple_binding(harness),
    )
    assert output.result_kind == "answer"
    assert output.execution_path == "simple_workflow"
    assert output.upgraded_from_simple is False
    assert output.check_strength in ("structure", "deterministic")
    assert output.body == "简化答案：2"
    assert output.candidate_generation is None
    assert output.candidate_id is None


@pytest.mark.asyncio
async def test_real_simple_answer_freezes_real_metering() -> None:
    """真实简化运行 1 次模型请求、计入真实 token：协议字段不得为 null。"""
    harness = _simple_harness("简化答案：2")
    result = await _run_simple(harness)

    output = build_main_result(
        request=_request(answer_mode="concise"),
        result=result,
        binding=_simple_binding(harness),
    )

    snapshot = harness.budget.snapshot()
    assert output.model_requests_started == snapshot.model_requests_started == 1
    assert output.charged_tokens == snapshot.charged_tokens == 15
    assert output.solver_turns_started == snapshot.solver_turns_started
    assert output.tool_calls_started == snapshot.tool_calls_started
    assert output.verification_turns_started == snapshot.verification_turns_started
    assert output.usage_estimated is False


@pytest.mark.asyncio
async def test_real_simple_deterministic_answer_freezes_metering() -> None:
    """确定性简化放行同样冻结真实计量与真实检查项。"""
    from test_dual_path_simple_workflow import (
        _candidate_payload,
        _check_payload,
        _harness,
        _json,
        _response,
        _run,
        _scripted,
        _workflow,
    )

    harness = _harness(
        _scripted(
            _response(
                content=_json(
                    _candidate_payload(
                        content="确定性正文",
                        checks=(_check_payload(),),
                    )
                )
            )
        ),
        run_id=UUID(RUN_UUID),
    )
    result = await _run(_workflow(harness, mode="concise"))

    output = build_main_result(
        request=_request(answer_mode="concise"),
        result=result,
        binding=_simple_binding(harness),
    )
    assert output.check_strength == "deterministic"
    assert output.model_requests_started == 1
    assert output.tool_calls_started == 1
    assert output.charged_tokens is not None


@pytest.mark.asyncio
async def test_metering_is_frozen_at_release_not_read_later() -> None:
    """释放之后活动预算继续计量：输出仍对应释放时刻的冻结事实。"""
    harness = _simple_harness("冻结计量正文")
    result = await _run_simple(harness)
    binding = _simple_binding(harness)

    frozen = result.binding
    assert frozen is not None and frozen.frozen_budget_snapshot is not None
    released_charged = frozen.frozen_budget_snapshot.charged_tokens

    # 释放之后再发生一次真实计量（直接结算一笔）。
    from agent.dual_path.usage import ModelTokenEstimate, ReportedModelUsage

    reservation = harness.budget.reserve_model_request(
        purpose="work",
        estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=5),
    )
    harness.budget.confirm(reservation)
    harness.budget.settle_model_request(
        reservation, ReportedModelUsage(total_tokens=1_000)
    )
    assert harness.budget.snapshot().charged_tokens > released_charged

    output = build_main_result(
        request=_request(answer_mode="concise"),
        result=result,
        binding=binding,
    )
    assert output.charged_tokens == released_charged


@pytest.mark.asyncio
async def test_real_simple_clarification_reports_simple_workflow() -> None:
    harness = _simple_clarification_harness()
    result = await _run_simple(harness)
    assert isinstance(result, ClarificationResult)

    output = build_main_result(
        request=_request(answer_mode="concise"),
        result=result,
        binding=_simple_binding(harness),
    )
    assert output.result_kind == "clarification"
    assert output.execution_path == "simple_workflow"
    assert output.upgraded_from_simple is False
    assert output.check_strength is None
    assert output.body == "请补充单位。"
    assert output.missing_information == ("单位",)
    # 简化补问同样报告真实计量，不再退化成未知。
    snapshot = harness.budget.snapshot()
    assert output.model_requests_started == snapshot.model_requests_started == 1
    assert output.charged_tokens == snapshot.charged_tokens == 15


@pytest.mark.asyncio
async def test_real_controller_answer_maps_to_agent_semantic() -> None:
    from test_dual_path_revision_controller import _approved_response, _scripted

    harness = _controller_harness(checker_handler=_scripted(_approved_response()))
    release = await _run_controller(harness)
    assert isinstance(release, ControllerRelease)

    output = build_main_result(
        request=_request(answer_mode="auto"),
        result=release,
        binding=_controller_binding(harness),
    )
    assert output.result_kind == "answer"
    assert output.execution_path == "agent"
    assert output.check_strength == "semantic"
    assert output.candidate_generation == 1
    assert output.candidate_id is not None
    assert output.body == "结论：2+2=4。"
    assert output.revision_count == 0
    # 真实台账事实：预算快照里的真实计数被如实报告。
    snapshot = harness.budget.snapshot()
    assert output.solver_turns_started == snapshot.solver_turns_started
    assert output.model_requests_started == snapshot.model_requests_started


@pytest.mark.asyncio
async def test_real_controller_answer_after_revision_maps_new_candidate() -> None:
    """一次修正后**答案放行**：候选代次与修正次数都取真实事实。"""
    from test_dual_path_revision_controller import (
        _approved_response,
        _revision_response,
        _scripted,
    )

    harness = _controller_harness(
        checker_handler=_scripted(
            _revision_response(description="第一版缺少依据说明。"),
            _approved_response(),
        )
    )
    release = await _run_controller(harness)
    assert isinstance(release, ControllerRelease)

    # 修正后再次通过：候选代次必须反映真实的新候选。
    output = build_main_result(
        request=_request(answer_mode="auto"),
        result=release,
        binding=_controller_binding(harness),
    )
    assert output.candidate_generation == 2
    assert output.revision_count == 1


@pytest.mark.asyncio
async def test_real_controller_first_clarification_reports_zero_revisions() -> None:
    """真实首次核查补问：修正次数就是 0，且路径为 agent。"""
    from test_dual_path_revision_controller import (
        _checker_clarification_response,
        _scripted,
    )

    harness = _controller_harness(
        checker_handler=_scripted(_checker_clarification_response())
    )
    outcome = await _run_controller(harness)
    assert isinstance(outcome, ControllerClarification)
    assert outcome.revision_count == 0

    output = build_main_result(
        request=_request(answer_mode="auto"),
        result=outcome,
        binding=_controller_binding(harness),
    )
    assert output.result_kind == "clarification"
    assert output.execution_path == "agent"
    assert output.revision_count == 0
    assert output.body == outcome.clarification.question
    assert output.missing_information == tuple(
        outcome.clarification.missing_information
    )


@pytest.mark.asyncio
async def test_real_controller_post_revision_clarification_reports_real_revisions() -> None:
    """一次修正后补问：修正次数必须映射真实值 1，不得写死 0。"""
    from test_dual_path_revision_controller import (
        _checker_clarification_response,
        _revision_response,
        _scripted,
    )

    harness = _controller_harness(
        checker_handler=_scripted(
            _revision_response(description="第一版缺少依据说明。"),
            _checker_clarification_response(),
        )
    )
    outcome = await _run_controller(harness)
    assert isinstance(outcome, ControllerClarification)
    assert outcome.revision_count == 1
    assert outcome.check_count == 2

    output = build_main_result(
        request=_request(answer_mode="auto"),
        result=outcome,
        binding=_controller_binding(harness),
    )
    assert output.revision_count == 1
    assert output.verification_turns_started == (
        harness.budget.snapshot().verification_turns_started
    )


@pytest.mark.asyncio
async def test_real_controller_post_revision_solver_clarification_metering() -> None:
    """修正后**解题侧**补问：修正次数同样是真实值 1。"""
    from test_dual_path_revision_controller import (
        _candidate_payload,
        _harness,
        _json,
        _response,
        _revision_response,
        _scripted,
        _solver_clarification_response,
    )

    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="第一版"))),
            _solver_clarification_response(),
        ),
        checker_handler=_scripted(_revision_response(description="第一版缺少依据说明。")),
        run_id=UUID(RUN_UUID),
    )
    outcome = await _run_controller(harness)
    assert isinstance(outcome, ControllerClarification)
    assert outcome.source_role == "solver"
    assert outcome.revision_count == 1

    output = build_main_result(
        request=_request(answer_mode="auto"),
        result=outcome,
        binding=_controller_binding(harness),
    )
    assert output.revision_count == 1
    assert output.execution_path == "agent"


@pytest.mark.asyncio
async def test_real_revision_then_approval_releases_only_new_candidate() -> None:
    from test_dual_path_revision_controller import (
        _candidate_payload,
        _harness,
        _json,
        _response,
        _revision_response,
        _approved_response,
        _scripted,
    )

    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="第一版"))),
            _response(content=_json(_candidate_payload(content="第二版"))),
        ),
        checker_handler=_scripted(
            _revision_response(description="第一版缺少依据说明。"),
            _approved_response(),
        ),
        run_id=UUID(RUN_UUID),
    )
    release = await _run_controller(harness)
    assert isinstance(release, ControllerRelease)

    output = build_main_result(
        request=_request(answer_mode="auto"),
        result=release,
        binding=_controller_binding(harness),
    )
    assert output.body == "第二版"
    assert output.candidate_generation == 2


# ---------------------------------------------------------------------------
# 反例：身份、冻结与冒充
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_post_release_body_mutation_is_rejected() -> None:
    """控制器通过后改写候选正文：不得发布改写内容。"""
    from test_dual_path_revision_controller import _approved_response, _scripted

    harness = _controller_harness(checker_handler=_scripted(_approved_response()))
    release = await _run_controller(harness)
    assert isinstance(release, ControllerRelease)

    object.__setattr__(release.answer.candidate, "content", "被篡改的正文")

    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="auto"),
            result=release,
            binding=_controller_binding(harness),
        )
    assert error.value.code == "dual_path_release_mismatch"


@pytest.mark.asyncio
async def test_other_run_simple_result_is_rejected() -> None:
    """别的运行的真实简化结果不得当作本次运行释放。"""
    harness = _simple_harness("别的运行的答案")
    result = await _run_simple(harness)

    other = _request(run_id="c0ffee00-0000-4000-8000-0000000000ff", answer_mode="concise")
    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=other,
            result=result,
            binding=_simple_binding(harness),
        )
    assert error.value.code == "dual_path_release_mismatch"


@pytest.mark.asyncio
async def test_other_run_controller_result_is_rejected() -> None:
    from test_dual_path_revision_controller import _approved_response, _scripted

    harness = _controller_harness(checker_handler=_scripted(_approved_response()))
    release = await _run_controller(harness)

    other = _request(run_id="c0ffee00-0000-4000-8000-0000000000ff", answer_mode="auto")
    with pytest.raises(DualPathBridgeError):
        build_main_result(
            request=other,
            result=release,
            binding=_controller_binding(harness),
        )


@pytest.mark.asyncio
async def test_hand_built_binding_with_matching_fields_is_still_rejected() -> None:
    """手工构造**字段完全一致**的绑定 DTO 仍不能冒充真实释放。"""
    harness = _simple_harness("真实正文")
    result = await _run_simple(harness)
    real = result.binding
    assert real is not None

    forged = SimpleReleaseBinding(
        run_id=real.run_id,
        mode=real.mode,
        budget=real.budget,
        executor=real.executor,
        release_kind=real.release_kind,
        strength=real.strength,
        checked_item_count=real.checked_item_count,
        calculation_evidence_id=real.calculation_evidence_id,
        frozen_content=real.frozen_content,
        frozen_missing_information=real.frozen_missing_information,
    )

    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=CheckedCandidateResult(
                kind="checked_candidate",
                candidate=result.candidate,
                report=result.report,
                call_records=result.call_records,
                binding=forged,
            ),
            binding=_simple_binding(harness),
        )
    assert error.value.code == "dual_path_release_unissued"


@pytest.mark.asyncio
async def test_replaced_binding_is_rejected() -> None:
    """把真实释放结果里的绑定换成同类型新对象：拒绝。"""
    from dataclasses import replace

    harness = _simple_harness("真实正文")
    result = await _run_simple(harness)
    real = result.binding
    assert real is not None

    swapped = replace(result, binding=replace(real))

    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=swapped,
            binding=_simple_binding(harness),
        )
    assert error.value.code == "dual_path_release_unissued"


@pytest.mark.asyncio
async def test_post_release_missing_information_tamper_is_rejected() -> None:
    """真实补问释放后改写缺项：不得发布改写内容。"""
    harness = _simple_clarification_harness()
    result = await _run_simple(harness)
    assert isinstance(result, ClarificationResult)

    object.__setattr__(
        result.clarification,
        "missing_information",
        ["被篡改的缺项", "第二条"],
    )

    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=_simple_binding(harness),
        )
    assert error.value.code == "dual_path_release_mismatch"


@pytest.mark.asyncio
async def test_real_clarification_freezes_full_missing_information() -> None:
    """补问权威快照覆盖完整、有序缺项，合法释放照常发布。"""
    harness = _simple_clarification_harness()
    result = await _run_simple(harness)

    output = build_main_result(
        request=_request(answer_mode="concise"),
        result=result,
        binding=_simple_binding(harness),
    )
    assert output.result_kind == "clarification"
    assert output.missing_information == ("单位",)
    assert result.binding is not None
    assert result.binding.frozen_missing_information == ("单位",)


@pytest.mark.asyncio
async def test_post_release_clarification_question_tamper_is_rejected() -> None:
    """补问问题被改写同样拒绝。"""
    harness = _simple_clarification_harness()
    result = await _run_simple(harness)

    object.__setattr__(result.clarification, "question", "被改写的问题")

    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=_simple_binding(harness),
        )
    assert error.value.code == "dual_path_release_mismatch"


def test_hand_built_objects_cannot_impersonate_a_real_release() -> None:
    """人工构造同类型对象没有真实释放绑定，固定拒绝。"""
    fake_checked = CheckedCandidateResult(
        kind="checked_candidate",
        candidate=AnswerCandidate(content="伪造的简化放行"),
        report=_fake_report(),
    )
    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=fake_checked,
            binding=DualPathRunBinding(
                run_id=UUID(RUN_UUID),
                answer_mode="concise",
                budget=object(),
                executor=object(),
            ),
        )
    assert error.value.code == "dual_path_release_unbound"


def _fake_report():
    from agent.dual_path.simple_workflow import SimpleCheckReport

    return SimpleCheckReport(
        strength="structure",
        calculation_evidence_id=None,
        checked_item_count=0,
    )


def test_bare_candidate_is_not_release_evidence() -> None:
    canary = "UNCHECKED-CANDIDATE-CANARY-44120"
    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=AnswerCandidate(content=canary),
            binding=DualPathRunBinding(
                run_id=UUID(RUN_UUID),
                answer_mode="concise",
                budget=object(),
                executor=object(),
            ),
        )
    assert error.value.code == "dual_path_result_invalid"
    assert canary not in str(error.value)


@pytest.mark.asyncio
async def test_missing_binding_dependency_rejects_real_release() -> None:
    """没有执行器交来的期望身份：真实释放也不放行。"""
    harness = _simple_harness("简化答案")
    result = await _run_simple(harness)

    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=None,
        )
    assert error.value.code == "dual_path_release_unbound"


@pytest.mark.asyncio
async def test_wrong_budget_identity_is_rejected() -> None:
    """释放绑定引用的不是本次运行的预算/执行器：拒绝。"""
    harness = _simple_harness("简化答案")
    result = await _run_simple(harness)

    wrong = DualPathRunBinding(
        run_id=harness.run_id,
        answer_mode="concise",
        budget=object(),
        executor=harness.executor,
    )
    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=wrong,
        )
    assert error.value.code == "dual_path_release_mismatch"


@pytest.mark.asyncio
async def test_answer_mode_mismatch_is_rejected() -> None:
    harness = _simple_harness("简化答案")
    result = await _run_simple(harness)

    # 请求声称 deep，但真实运行的是 concise 简化路径。
    with pytest.raises(DualPathBridgeError):
        build_main_result(
            request=_request(answer_mode="deep"),
            result=result,
            binding=_simple_binding(harness),
        )


# ---------------------------------------------------------------------------
# 动态保密与步骤
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_candidate_body_only_on_release_channel_not_steps() -> None:
    secret = "ANSWER-SECRET-CANARY-91731"
    harness = _simple_harness(secret)
    result = await _run_simple(harness)

    recorder = StepRecorder()
    recorder.record(
        role="simple_generator",
        stage="generating_candidate",
        status="succeeded",
        evidence_refs=("candidate.not.body:1",),
    )
    assert secret not in repr(recorder.to_protocol_steps())

    output = build_main_result(
        request=_request(answer_mode="concise"),
        result=result,
        binding=_simple_binding(harness),
    )
    # 正对照：正文确实通过受控释放通道可见。
    assert output.body == secret


@pytest.mark.asyncio
async def test_rejected_release_is_retired_when_result_is_dropped() -> None:
    """被拒绝/被放弃的释放：结果对象回收后登记不再强持有预算与执行器。"""
    import gc
    import weakref

    from agent.dual_path import simple_workflow as simple_module

    harness = _simple_harness("生命周期正文")
    result = await _run_simple(harness)
    binding = result.binding
    assert binding is not None

    run_id = binding.run_id
    budget_ref = weakref.ref(binding.budget)
    executor_ref = weakref.ref(binding.executor)

    # 未消费时仍可验证（合法结果尚待消费）。
    assert simple_module.is_issued_release(binding) is True
    assert simple_module._ISSUED_RELEASES.get(run_id) is binding

    # 放弃全部外部引用。
    del binding
    del result
    del harness
    gc.collect()

    assert simple_module._ISSUED_RELEASES.get(run_id) is None
    assert budget_ref() is None
    assert executor_ref() is None


@pytest.mark.asyncio
async def test_two_run_interleaving_cleanup_does_not_affect_other_run() -> None:
    """两运行交错：清理失败运行 A 不影响合法运行 B 的发布资格。"""
    import gc

    from agent.dual_path import simple_workflow as simple_module

    harness_a = _simple_harness("运行 A 正文")
    result_a = await _run_simple(harness_a)

    run_b_uuid = "c0ffee00-0000-4000-8000-0000000000b2"
    harness_b = _simple_harness("运行 B 正文", run_id=UUID(run_b_uuid))
    result_b = await _run_simple(harness_b)
    binding_b = result_b.binding
    assert binding_b is not None

    run_a = result_a.binding.run_id
    run_b = binding_b.run_id

    # A 因正文篡改被拒（不放行，也不撤销别人的登记）。
    object.__setattr__(result_a.candidate, "content", "被改写")
    with pytest.raises(DualPathBridgeError):
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result_a,
            binding=_simple_binding(harness_a),
        )

    # 放弃 A 的全部引用并回收。
    del result_a
    del harness_a
    gc.collect()
    assert simple_module._ISSUED_RELEASES.get(run_a) is None

    # B 仍可验证并正常发布。
    assert simple_module.is_issued_release(binding_b) is True
    output = build_main_result(
        request=_request(answer_mode="concise", run_id=run_b_uuid),
        result=result_b,
        binding=_simple_binding(harness_b),
    )
    assert output.body == "运行 B 正文"
    # 成功消费后 B 的登记被撤销（单次消费）。
    assert simple_module._ISSUED_RELEASES.get(run_b) is None


@pytest.mark.asyncio
async def test_controller_release_retires_after_success() -> None:
    """控制器释放：成功消费撤销登记；未消费的另一次运行保持可验证。"""
    from agent.dual_path import revision_controller as controller_module
    from test_dual_path_revision_controller import _approved_response, _scripted

    harness = _controller_harness(checker_handler=_scripted(_approved_response()))
    release = await _run_controller(harness)
    assert isinstance(release, ControllerRelease)

    binding = release.binding
    assert binding is not None
    assert controller_module.is_issued_release(binding) is True

    output = build_main_result(
        request=_request(answer_mode="auto"),
        result=release,
        binding=_controller_binding(harness),
    )
    assert output.result_kind == "answer"
    assert controller_module._ISSUED_RELEASES.get(binding.run_id) is None


@pytest.mark.asyncio
async def test_rejected_release_stays_revoked_after_fields_restored() -> None:
    """被拒后立即失去发布资格：恢复字段再提交仍拒绝（不等待 GC）。"""
    from agent.dual_path import simple_workflow as simple_module

    harness = _simple_harness("撤销正文")
    result = await _run_simple(harness)
    binding = result.binding
    assert binding is not None

    original_content = result.candidate.content
    object.__setattr__(result.candidate, "content", "被篡改")
    with pytest.raises(DualPathBridgeError) as first_error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=_simple_binding(harness),
        )
    assert first_error.value.code == "dual_path_release_mismatch"

    # 结果与绑定引用都还在（未等 GC），资格已撤销。
    assert simple_module.is_issued_release(binding) is False

    # 恢复正文后再次提交：仍被拒绝（同一对象不再有发布资格）。
    object.__setattr__(result.candidate, "content", original_content)
    assert result.candidate.content == original_content
    with pytest.raises(DualPathBridgeError) as second_error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=_simple_binding(harness),
        )
    assert second_error.value.code == "dual_path_release_unissued"


@pytest.mark.asyncio
async def test_legal_result_is_single_use() -> None:
    """合法待消费结果仍有效；成功消费后第二次提交被拒。"""
    from agent.dual_path import simple_workflow as simple_module

    harness = _simple_harness("单次消费正文")
    result = await _run_simple(harness)
    binding = result.binding
    assert binding is not None and simple_module.is_issued_release(binding) is True

    output = build_main_result(
        request=_request(answer_mode="concise"),
        result=result,
        binding=_simple_binding(harness),
    )
    assert output.body == "单次消费正文"
    assert simple_module.is_issued_release(binding) is False

    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=_simple_binding(harness),
        )
    assert error.value.code == "dual_path_release_unissued"


@pytest.mark.asyncio
async def test_revocation_is_identity_based_and_spares_other_runs() -> None:
    """撤销按对象同一性执行：伪造绑定不能撤销别的真实运行。"""
    from dataclasses import replace

    from agent.dual_path import simple_workflow as simple_module
    from services.dual_path_runtime_bridge import revoke_release

    run_b_uuid = "c0ffee00-0000-4000-8000-0000000000b3"
    harness_b = _simple_harness("运行 B 正文", run_id=UUID(run_b_uuid))
    result_b = await _run_simple(harness_b)
    binding_b = result_b.binding
    assert binding_b is not None

    # 伪造一个与 B 同类型、字段相同的绑定（不同对象）并尝试撤销。
    forged = replace(binding_b)
    forged_carrier = replace(result_b, binding=forged)
    revoke_release(forged_carrier)

    # B 的真实签发记录毫发无损。
    assert simple_module.is_issued_release(binding_b) is True
    output = build_main_result(
        request=_request(answer_mode="concise", run_id=run_b_uuid),
        result=result_b,
        binding=_simple_binding(harness_b),
    )
    assert output.body == "运行 B 正文"


@pytest.mark.asyncio
async def test_observation_rejection_also_revokes_release() -> None:
    """观察不完整导致的桥接拒绝同样立即撤销签发资格。"""
    from agent.dual_path import simple_workflow as simple_module
    from agent.dual_path.tool_executor import ReadOnlyToolExecutor
    from agent.dual_path.tool_executor import ToolDependencies
    from services.dual_path_runtime_bridge import StepRecorder
    from test_dual_path_tool_executor import (
        _budget as _tt_budget,
        _context as _tt_context,
        _FakeEmbedding,
        _ScriptedPool,
        _event_row,
        _search_script,
    )

    harness = _simple_harness("观察失败正文")
    result = await _run_simple(harness)
    binding = result.binding
    assert binding is not None
    assert simple_module.is_issued_release(binding) is True

    class _BrokenRecorder(StepRecorder):
        def record_action(self, fact):  # type: ignore[override]
            raise RuntimeError("SENSITIVE-CALLBACK-MARKER")

    executor = ReadOnlyToolExecutor(
        context=_tt_context(),
        budget=_tt_budget(),
        dependencies=ToolDependencies(
            memory_pool=_ScriptedPool(_search_script(events=[_event_row()])),
            embedding_dependency=_FakeEmbedding(),
        ),
        on_action=_BrokenRecorder().record_action,
    )

    from agent.dual_path.types import ToolCallIntent

    await executor.execute(
        ToolCallIntent(tool_name="memory_search", arguments={"query": "求导"}),
        purpose="work",
    )
    assert executor.observation_diagnostics() == ("observation_callback_failed",)

    # 把结果里的绑定换到这台观察失败的执行器上：桥接拒绝且撤销。
    object.__setattr__(binding, "executor", executor)

    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=DualPathRunBinding(
                run_id=harness.run_id,
                answer_mode="concise",
                budget=harness.budget,
                executor=executor,
            ),
        )
    assert error.value.code == "dual_path_observation_incomplete"

    # 结果与绑定强引用仍在：资格已撤销，未等 GC。
    assert simple_module.is_issued_release(binding) is False

    # 恢复观察条件（清掉固定诊断，模拟下游观察恢复）后再次提交：仍拒绝。
    executor._observation_failures.clear()  # type: ignore[attr-defined]
    assert executor.observation_diagnostics() == ()
    with pytest.raises(DualPathBridgeError) as second:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=DualPathRunBinding(
                run_id=harness.run_id,
                answer_mode="concise",
                budget=harness.budget,
                executor=executor,
            ),
        )
    assert second.value.code == "dual_path_release_unissued"


@pytest.mark.asyncio
async def test_legal_observation_and_another_run_stay_publishable() -> None:
    """合法观察与另一运行 B 不受观察检查撤销影响（合法对照）。"""
    from agent.dual_path import simple_workflow as simple_module
    from test_dual_path_tool_executor import (
        _FakeEmbedding,
        _ScriptedPool,
        _event_row,
        _search_script,
    )

    # 合法观察：无失败诊断。
    from agent.dual_path.tool_executor import ReadOnlyToolExecutor
    from agent.dual_path.tool_executor import ToolDependencies
    from agent.dual_path.types import ToolCallIntent
    from services.dual_path_runtime_bridge import StepRecorder
    from test_dual_path_tool_executor import _budget as _tt_budget, _context as _tt_context

    recorder = StepRecorder()
    healthy = ReadOnlyToolExecutor(
        context=_tt_context(),
        budget=_tt_budget(),
        dependencies=ToolDependencies(
            memory_pool=_ScriptedPool(_search_script(events=[_event_row()])),
            embedding_dependency=_FakeEmbedding(),
        ),
        on_action=recorder.record_action,
    )
    await healthy.execute(
        ToolCallIntent(tool_name="memory_search", arguments={"query": "求导"}),
        purpose="work",
    )
    assert healthy.observation_diagnostics() == ()

    # 另一运行 B 的合法发布不受影响。
    run_b_uuid = "c0ffee00-0000-4000-8000-0000000000b4"
    harness_b = _simple_harness("运行 B 正文", run_id=UUID(run_b_uuid))
    result_b = await _run_simple(harness_b)
    assert simple_module.is_issued_release(result_b.binding) is True

    output = build_main_result(
        request=_request(answer_mode="concise", run_id=run_b_uuid),
        result=result_b,
        binding=_simple_binding(harness_b),
    )
    assert output.body == "运行 B 正文"


@pytest.mark.asyncio
async def test_controller_teardown_failure_revokes_issued_release() -> None:
    """签发后收尾/最终复核失败：立即撤销该结果的资格，且不能再发布正文。"""
    import asyncio as _asyncio

    from agent.dual_path import revision_controller as controller_module
    from agent.dual_path.revision_controller import RevisionController
    from test_dual_path_revision_controller import (
        _approved_response,
        _controller,
        _loop,
        _run as _rc_run,
        _scripted,
    )

    harness = _controller_harness(checker_handler=_scripted(_approved_response()))
    loop = _loop(harness)
    controller = _controller(harness, loop)

    captured: list[object] = []
    original_drive = RevisionController._drive
    original_publishable = RevisionController._require_publishable

    async def recording_drive(self):
        outcome = await original_drive(self)
        captured.append(outcome)
        return outcome

    def failing_publishable(self) -> None:
        raise RuntimeError("SENSITIVE-TEARDOWN-MARKER")

    RevisionController._drive = recording_drive  # type: ignore[method-assign]
    RevisionController._require_publishable = failing_publishable  # type: ignore[method-assign]
    try:
        with pytest.raises(RuntimeError):
            await _rc_run(controller)
    finally:
        RevisionController._drive = original_drive  # type: ignore[method-assign]
        RevisionController._require_publishable = original_publishable  # type: ignore[method-assign]

    # 真实签发确实发生过，且结果引用仍在。
    assert len(captured) == 1
    outcome = captured[0]
    binding = getattr(outcome, "binding", None)
    assert binding is not None
    # 资格已立即失效（未等 GC）。
    assert controller_module.is_issued_release(binding) is False

    # 再次桥接该结果：拒绝且零正式正文。
    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="auto"),
            result=outcome,
            binding=_controller_binding(harness),
        )
    assert error.value.code == "dual_path_release_unissued"
    assert controller.sealed is True  # 借用实例仍按既定语义封存


@pytest.mark.asyncio
async def test_controller_cancel_after_issuance_revokes_and_propagates() -> None:
    """签发后取消：撤销资格、原样传播 CancelledError、不覆盖取消。"""
    import asyncio as _asyncio

    from agent.dual_path import revision_controller as controller_module
    from agent.dual_path.revision_controller import RevisionController
    from test_dual_path_revision_controller import (
        _approved_response,
        _controller,
        _loop,
        _run as _rc_run,
        _scripted,
    )

    harness = _controller_harness(checker_handler=_scripted(_approved_response()))
    controller = _controller(harness, _loop(harness))

    captured: list[object] = []
    original_drive = RevisionController._drive
    original_close = RevisionController._close_owned_checkers

    async def recording_drive(self):
        outcome = await original_drive(self)
        captured.append(outcome)
        return outcome

    async def cancelling_close(self) -> None:
        raise _asyncio.CancelledError()

    RevisionController._drive = recording_drive  # type: ignore[method-assign]
    RevisionController._close_owned_checkers = cancelling_close  # type: ignore[method-assign]
    try:
        with pytest.raises(_asyncio.CancelledError):
            await _rc_run(controller)
    finally:
        RevisionController._drive = original_drive  # type: ignore[method-assign]
        RevisionController._close_owned_checkers = original_close  # type: ignore[method-assign]

    binding = getattr(captured[0], "binding", None)
    assert binding is not None
    assert controller_module.is_issued_release(binding) is False


@pytest.mark.asyncio
async def test_controller_normal_teardown_keeps_issuance_and_other_run_unaffected() -> None:
    """合法对照：正常收尾的结果在桥接消费前仍然有效；另一运行不受影响。"""
    from agent.dual_path import revision_controller as controller_module
    from test_dual_path_revision_controller import _approved_response, _scripted

    harness = _controller_harness(checker_handler=_scripted(_approved_response()))
    release = await _run_controller(harness)
    assert isinstance(release, ControllerRelease)
    assert release.binding is not None
    # 成功返回的结果在消费前必须仍然有效。
    assert controller_module.is_issued_release(release.binding) is True

    output = build_main_result(
        request=_request(answer_mode="auto"),
        result=release,
        binding=_controller_binding(harness),
    )
    assert output.result_kind == "answer"
    assert output.body == "结论：2+2=4。"


def test_step_recorder_assigns_monotonic_sequence_and_rejects_illegal() -> None:
    recorder = StepRecorder()
    first = recorder.record(role="classifier", stage="classifying", status="succeeded")
    second = recorder.record(
        role="solver",
        stage="calculating",
        action="call_tool",
        status="succeeded",
        evidence_refs=("calc.evidence:1",),
    )
    assert (first.sequence, second.sequence) == (1, 2)
    assert [step.sequence for step in recorder.to_protocol_steps()] == [1, 2]

    with pytest.raises(Exception):
        recorder.record(role="not-a-role", stage="checking", status="succeeded")

    with pytest.raises(Exception):
        recorder.record(role="checker", stage="checking", status="unknown-status")


def test_step_recorder_notifies_only_after_validated_registration(capsys):
    observed = []
    holder = {}

    def observer(step):
        observed.append((step, holder["recorder"].steps))

    recorder = StepRecorder(_observer=observer)
    holder["recorder"] = recorder
    step = recorder.record(role="classifier", stage="classifying", status="started")
    assert observed == [(step, (step,))]

    def broken_observer(_step):
        raise RuntimeError("SYNTHETIC_PRIVATE_OBSERVER_SENTINEL")

    recorder._observer = broken_observer
    registered = recorder.record(role="classifier", stage="classifying", status="succeeded")
    assert recorder.steps[-1] is registered
    stderr = capsys.readouterr().err
    assert "answer_diagnostic_observer_failed" in stderr
    assert "SYNTHETIC_PRIVATE_OBSERVER_SENTINEL" not in stderr

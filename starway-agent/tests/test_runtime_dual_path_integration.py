"""任务 14：双路径主线经**正式** RuntimeWorkflowExecutor 与 RuntimeStreamService 的集成用例。

用真实的 RunBudget / ReadOnlyToolExecutor / RunRoleModelClient 跑真实的
SimpleWorkflow / RevisionController，把真实释放结果经薄桥接送进正式流服务，
断言事件序列、发布前终态复核、有界收口与图片三态提前结束。
"""

from __future__ import annotations

import asyncio
import json
import pathlib
import sys
from typing import Any
from uuid import UUID, uuid4

import pytest

_TESTS_DIR = pathlib.Path(__file__).resolve().parent
if str(_TESTS_DIR) not in sys.path:
    sys.path.insert(0, str(_TESTS_DIR))

from agent.dual_path.budget import RunBudget, RunBudgetLimits  # noqa: E402
from contracts.agent_runtime import AgentRuntimeRequest  # noqa: E402
from services.dual_path_runtime_bridge import (  # noqa: E402
    DualPathBridgeError,
    DualPathRunBinding,
    StepRecorder,
)
from services.runtime_executor import (  # noqa: E402
    DualPathWorkflowDependencies,
    MainWorkflowDependencies,
    RuntimeWorkflowDependencies,
    RuntimeWorkflowExecutor,
    SideWorkflowDependencies,
)
from services.runtime_stream_service import (  # noqa: E402
    RuntimeMainResult,
    RuntimeStep,
    RuntimeStreamService,
)

RUN_UUID = "c0ffee00-0000-4000-8000-0000000000bb"
MESSAGE = "c0ffee00-0000-4000-8000-0000000000aa"
USER = "c0ffee00-0000-4000-8000-0000000000cc"
CONV = "c0ffee00-0000-4000-8000-0000000000dd"
IMAGE_ID = "c0ffee00-0000-4000-8000-0000000000e1"


class _UnusedContextRepository:
    async def load(self, request: object) -> object:  # pragma: no cover
        raise AssertionError("双路径分支不应读取主线上下文")


def _request_payload(**overrides: Any) -> dict[str, Any]:
    payload: dict[str, Any] = {
        "contract_version": "1.5",
        "request_id": "req-dual-1",
        "run_id": RUN_UUID,
        "mode": "main",
        "execution_selection": "dual_path",
        "answer_mode": "concise",
        "user": {"id": USER, "role": "student"},
        "conversation": {
            "id": CONV,
            "subject": "math",
            "education_stage": "high",
        },
        "message": {"id": MESSAGE, "sequence_number": 1, "content": "什么是全等三角形？"},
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
    return payload


def _request(**overrides: Any) -> AgentRuntimeRequest:
    payload = _request_payload(**overrides)
    if payload.get("execution_selection") is None:
        payload.pop("execution_selection", None)
    return AgentRuntimeRequest.model_validate(payload)


def _image_request(**overrides: Any) -> AgentRuntimeRequest:
    image = {
        "id": IMAGE_ID,
        "ordinal": 1,
        "mime_type": "image/png",
        "size_bytes": 1024,
        "width": 64,
        "height": 64,
        "sha256": "a" * 64,
        "fetch_url": "https://objects.test/vision/one.png",
        "expires_at": "2999-01-01T00:00:00+00:00",
    }
    return _request(images=[image], **overrides)


def _dependencies(
    *,
    runner: object | None,
    binding: DualPathRunBinding | None = None,
    vision_service: object | None = None,
) -> RuntimeWorkflowDependencies:
    return RuntimeWorkflowDependencies(
        context_repository=_UnusedContextRepository(),  # type: ignore[arg-type]
        main=MainWorkflowDependencies(
            model="unused",
            temperature=0.0,
            vector_store=None,
            llm_client=None,  # type: ignore[arg-type]
            question_planner=None,
            math_task_extractor=None,
            physics_modeler=None,
            solution_draft_generator=None,
            calculation_step_verifier=None,
            solution_verification_agent=None,
            solution_revision_agent=None,
        ),
        side=SideWorkflowDependencies(
            model="unused",
            temperature=0.0,
            llm_client=None,  # type: ignore[arg-type]
        ),
        vision_analysis_service=vision_service,  # type: ignore[arg-type]
        dual_path=(
            None
            if runner is None
            else DualPathWorkflowDependencies(
                runner=runner,  # type: ignore[arg-type]
                binding=binding,  # type: ignore[arg-type]
            )
        ),
    )


async def _collect(service: RuntimeStreamService, request: object) -> list[dict]:
    events: list[dict] = []
    async for line in service.stream(request):  # type: ignore[arg-type]
        events.append(json.loads(line))
    return events


# ---------------------------------------------------------------------------
# 真实领域运行辅助
# ---------------------------------------------------------------------------


def _simple_harness(content: str = "全等三角形能完全重合。", *, run_id=None):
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


def _simple_binding(harness: object) -> DualPathRunBinding:
    return DualPathRunBinding(
        run_id=harness.run_id,  # type: ignore[attr-defined]
        answer_mode="concise",
        budget=harness.budget,  # type: ignore[attr-defined]
        executor=harness.executor,  # type: ignore[attr-defined]
    )


def _controller_harness(**kwargs: Any):
    from test_dual_path_revision_controller import _harness

    return _harness(run_id=UUID(RUN_UUID), **kwargs)


def _controller_binding(harness: object) -> DualPathRunBinding:
    return DualPathRunBinding(
        run_id=harness.run_id,  # type: ignore[attr-defined]
        answer_mode="auto",
        budget=harness.budget,  # type: ignore[attr-defined]
        executor=harness.executor,  # type: ignore[attr-defined]
    )


# ---------------------------------------------------------------------------
# 真实简化放行 → 正式流服务
# ---------------------------------------------------------------------------


def test_real_simple_release_flows_through_production_stream() -> None:
    harness = _simple_harness()
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        from test_dual_path_simple_workflow import _run, _workflow

        assert vision_analysis is None
        recorder.record(role="classifier", stage="classifying", status="succeeded")
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    events = asyncio.run(_collect(service, _request()))
    kinds = [event["type"] for event in events]
    assert "delta" not in kinds
    assert kinds[-1] == "completed"
    assert "step" in kinds

    result = events[-1]["output"]
    assert result["result_kind"] == "answer"
    assert result["execution_path"] == "simple_workflow"
    assert result["body"] == "全等三角形能完全重合。"
    assert result["run_id"] == RUN_UUID
    assert result["protocol_version"] == "1.5"


@pytest.mark.asyncio
async def test_real_controller_release_flows_through_production_stream() -> None:
    from test_dual_path_revision_controller import (
        _approved_response,
        _controller,
        _loop,
        _run,
        _scripted,
    )

    harness = _controller_harness(
        solver_handler=_scripted(_response_of_candidate()),
        checker_handler=_scripted(_approved_response()),
    )
    binding = _controller_binding(harness)

    async def runner(request, recorder, vision_analysis):
        recorder.record(role="solver", stage="generating_candidate", status="succeeded")
        recorder.record(role="checker", stage="checking", status="succeeded")
        return await _run(_controller(harness, _loop(harness)))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    events = await _collect(service, _request(answer_mode="auto"))
    result = events[-1]["output"]
    assert result["result_kind"] == "answer"
    assert result["execution_path"] == "agent"
    assert result["check_strength"] == "semantic"
    assert result["run_id"] == RUN_UUID
    roles = [e["step"]["role"] for e in events if e["type"] == "step"]
    assert roles == ["solver", "checker"]


def _response_of_candidate():
    from test_dual_path_revision_controller import (
        _candidate_payload,
        _json,
        _response,
    )

    return _response(content=_json(_candidate_payload()))


# ---------------------------------------------------------------------------
# 未装配 · legacy · 未放行候选
# ---------------------------------------------------------------------------


def test_missing_dual_path_assembly_fails_before_any_model_request() -> None:
    executor = RuntimeWorkflowExecutor(_dependencies(runner=None))
    service = RuntimeStreamService(executor)

    events = asyncio.run(_collect(service, _request()))
    codes = [e.get("code") for e in events if e["type"] == "error"]
    assert codes == ["dual_path_unavailable"], events


def test_legacy_request_does_not_consume_dual_path_runner() -> None:
    called: list[int] = []

    async def runner(request, recorder, vision_analysis):  # pragma: no cover
        called.append(1)
        raise AssertionError("legacy 请求不应进入双路径运行器")

    executor = RuntimeWorkflowExecutor(
        _dependencies(runner=runner, binding=_simple_binding(_simple_harness()))
    )
    service = RuntimeStreamService(executor)

    events = asyncio.run(
        _collect(service, _request(execution_selection=None, answer_mode="auto"))
    )
    assert called == []
    assert any(event["type"] in {"error", "completed"} for event in events)


def test_unchecked_candidate_never_reaches_the_stream() -> None:
    from agent.dual_path.types import AnswerCandidate

    canary = "UNCHECKED-CANDIDATE-CANARY-44120"

    async def runner(request, recorder, vision_analysis):
        return AnswerCandidate(content=canary)

    executor = RuntimeWorkflowExecutor(
        _dependencies(runner=runner, binding=_simple_binding(_simple_harness()))
    )
    service = RuntimeStreamService(executor)

    events = asyncio.run(_collect(service, _request()))
    kinds = [event["type"] for event in events]
    assert "delta" not in kinds
    assert canary not in json.dumps(events, ensure_ascii=False)
    assert any(event["type"] == "error" for event in events), events
    assert [e for e in events if e["type"] == "completed"] == []


def test_post_release_mutation_during_step_delivery_blocks_publication() -> None:
    """步骤交付期间改写已释放候选：不得替换权威答案。"""
    from test_dual_path_revision_controller import (
        _approved_response,
        _controller,
        _loop,
        _run,
        _scripted,
    )

    harness = _controller_harness(
        solver_handler=_scripted(_response_of_candidate()),
        checker_handler=_scripted(_approved_response()),
    )
    binding = _controller_binding(harness)
    mutated: list[bool] = []

    async def runner(request, recorder, vision_analysis):
        release = await _run(_controller(harness, _loop(harness)))
        recorder.record(role="checker", stage="checking", status="succeeded")
        await asyncio.sleep(0)
        object.__setattr__(release.answer.candidate, "content", "被改写的正文")
        mutated.append(True)
        return release

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    events = asyncio.run(_collect(service, _request(answer_mode="auto")))
    assert mutated == [True]
    assert "被改写的正文" not in json.dumps(events, ensure_ascii=False)
    assert [e for e in events if e["type"] == "completed"] == []
    assert any(e["type"] == "error" for e in events), events


# ---------------------------------------------------------------------------
# 发布前终态复核（放行后 / 最后等待期间）
# ---------------------------------------------------------------------------


def _terminal_case(mutate) -> tuple[list[object], BaseException | None]:
    """放行后、**最后一个等待期间**施加终态变化：不得发布成功正文。

    用事件屏障把"释放已完成、运行器仍停在最后一个等待"这一时刻钉死，再施加
    关闭/到期，最后放行等待 —— 结果必须是有界受控失败且零主结果载荷。
    """
    from test_dual_path_simple_workflow import (
        _Clock,
        _budget,
        _harness,
        _candidate_payload,
        _json,
        _response,
        _run,
        _scripted,
        _workflow,
    )

    clock = _Clock(0.0)
    budget = _budget(clock=clock, deadline=1_000.0)
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="终态复核正文")))),
        budget=budget,
        clock=clock,
        run_id=UUID(RUN_UUID),
    )
    binding = DualPathRunBinding(
        run_id=harness.run_id,
        answer_mode="concise",
        budget=budget,
        executor=harness.executor,
    )
    started = asyncio.Event()
    proceed = asyncio.Event()

    async def runner(request, recorder, vision_analysis):
        release = await _run(_workflow(harness, mode="concise"))
        recorder.record(
            role="simple_generator", stage="generating_candidate", status="succeeded"
        )
        started.set()
        await proceed.wait()  # 最后一个等待
        return release

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    request = _request()

    async def drive() -> tuple[list[object], BaseException | None]:
        items: list[object] = []
        error: BaseException | None = None

        async def consume() -> None:
            nonlocal error
            try:
                async for item in executor(request):
                    items.append(item)
            except BaseException as exc:  # noqa: BLE001 - 先取异常再判定
                error = exc

        task = asyncio.ensure_future(consume())
        await started.wait()
        mutate(budget, clock)
        proceed.set()
        await task
        return items, error

    return asyncio.run(drive())


def test_release_then_budget_close_blocks_publication() -> None:
    items, error = _terminal_case(lambda budget, clock: budget.close())

    assert error is not None
    assert getattr(error, "code", None) == "budget_closed", error
    assert [item for item in items if isinstance(item, RuntimeMainResult)] == []
    assert "终态复核正文" not in json.dumps(
        [getattr(item, "step", None) for item in items], ensure_ascii=False, default=str
    )


def test_release_then_deadline_reached_blocks_publication() -> None:
    def mutate(budget, clock) -> None:
        clock.value = 2_000.0  # 越过 deadline=1000.0

    items, error = _terminal_case(mutate)

    assert error is not None
    assert getattr(error, "code", None) == "deadline_reached", error
    assert [item for item in items if isinstance(item, RuntimeMainResult)] == []


def test_main_result_guard_blocks_publication() -> None:
    """流服务在最后一次异步等待之后调用同步复核：抛错即改发错误帧。"""
    from services.runtime_executor import RuntimeWorkflowExecutionError

    harness = _simple_harness("守卫正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        from test_dual_path_simple_workflow import _run, _workflow

        recorder.record(
            role="simple_generator", stage="generating_candidate", status="succeeded"
        )
        return await _run(_workflow(harness, mode="concise"))

    class _GuardedExecutor:
        def __init__(self) -> None:
            self._inner = RuntimeWorkflowExecutor(
                _dependencies(runner=runner, binding=binding)
            )

        def begin_dual_path_request(self, request):  # type: ignore[no-untyped-def]
            return self._inner.begin_dual_path_request(request)

        def __call__(self, request):
            async def stream():
                async for item in self._inner(request):
                    if isinstance(item, RuntimeMainResult):
                        def _guard() -> None:
                            raise RuntimeWorkflowExecutionError(
                                code="budget_closed",
                                safe_message="运行预算已关闭，请重试",
                                retryable=True,
                            )

                        yield RuntimeMainResult(result=item.result, guard=_guard)
                        continue
                    yield item

            return stream()

    service = RuntimeStreamService(_GuardedExecutor())
    events = asyncio.run(_collect(service, _request()))

    assert [e for e in events if e["type"] == "completed"] == []
    assert any(e.get("code") == "budget_closed" for e in events), events
    assert "守卫正文" not in json.dumps(events, ensure_ascii=False)


@pytest.mark.parametrize("mutation", ["close", "overdraw", "deadline"])
def test_terminal_change_during_pin_final_wait_blocks_publication(
    mutation: str,
) -> None:
    """**最后一次异步等待**（Pin 终局等待）期间发生终态变化：不发布成功正文。

    终态在执行的同步复核**之后**施加：等执行器交出主结果、流服务进入 Pin 终局
    等待时再关闭/超支/到期，只能由流服务的发布前复核拦住。
    """
    from test_dual_path_simple_workflow import _Clock, _budget, _harness, _candidate_payload, _json, _response, _run, _scripted, _workflow

    clock = _Clock(0.0)
    budget = _budget(clock=clock, deadline=1_000.0)
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="Pin 等待正文")))),
        budget=budget,
        clock=clock,
        run_id=UUID(RUN_UUID),
    )
    binding = DualPathRunBinding(
        run_id=harness.run_id,
        answer_mode="concise",
        budget=budget,
        executor=harness.executor,
    )
    released = asyncio.Event()

    class _SlowPin:
        async def assess(self, request):
            await released.wait()
            if mutation == "close":
                budget.close()
            elif mutation == "overdraw":
                budget._closed_reason = "token_overdrawn"  # type: ignore[attr-defined]
            else:
                clock.value = 2_000.0
            try:
                await asyncio.Event().wait()
            except asyncio.CancelledError:
                # 吞掉第一次取消：收口仍必须有界，任务保留在册待回收。
                await asyncio.Event().wait()
            return None

    async def runner(request, recorder, vision_analysis):
        result = await _run(_workflow(harness, mode="concise"))
        released.set()
        return result

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(
        executor,
        pin_drift_detector=_SlowPin(),
        pin_drift_final_wait_seconds=0.05,
    )

    async def drive() -> tuple[list[dict], int, int]:
        started = asyncio.get_running_loop().time()
        events = await _collect(service, _request())
        elapsed = int((asyncio.get_running_loop().time() - started) * 1000)
        # 在事件循环仍存活时读取在册任务：收口已返回、吞取消的依赖仍在册。
        retained = len(service._owned_tasks)  # type: ignore[attr-defined]
        return events, elapsed, retained

    events, elapsed_ms, retained = asyncio.run(drive())

    expected = {
        "close": "budget_closed",
        "overdraw": "token_overdrawn",
        "deadline": "deadline_reached",
    }[mutation]

    assert [e for e in events if e["type"] == "completed"] == [], events
    assert any(e.get("code") == expected for e in events), (expected, events)
    assert "Pin 等待正文" not in json.dumps(events, ensure_ascii=False)
    # 有界收口：吞掉取消的 Pin 依赖拖不住关闭。
    assert elapsed_ms < 5_000, elapsed_ms
    # 未退出任务保留归属（不清空登记伪称已清理）。
    assert retained >= 1, retained


def _cancel_during_pin_wait(*, swallow_cancel: bool, request=None) -> tuple[list[dict], str | None, int, int]:
    """在"领域结果已交付、生产者已结束、流服务仍等 Pin"窗口内外部取消。

    返回（已完成事件, 预算 closed_reason, 耗时 ms, 在册任务数）。
    """
    from test_dual_path_simple_workflow import (
        _candidate_payload,
        _harness,
        _json,
        _response,
        _run,
        _scripted,
        _workflow,
    )

    harness = _simple_harness("取消窗口正文")
    binding = _simple_binding(harness)
    budget = harness.budget
    released = asyncio.Event()

    class _PendingPin:
        async def assess(self, request):
            await released.wait()
            try:
                await asyncio.Event().wait()
            except asyncio.CancelledError:
                if not swallow_cancel:
                    raise
                # 吞掉第一次取消：收口仍必须有界，任务留在册待回收。
                await asyncio.Event().wait()
            return None

    async def runner(request, recorder, vision_analysis):
        result = await _run(_workflow(harness, mode="concise"))
        released.set()
        return result

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(
        executor,
        pin_drift_detector=_PendingPin(),
        pin_drift_final_wait_seconds=30.0,
    )

    async def drive():
        collected: list[dict] = []

        async def consume():
            async for line in service.stream(stream_request):
                collected.append(json.loads(line))

        stream_request = request if request is not None else _request()
        task = asyncio.ensure_future(consume())
        # 等本次请求真正停在 Pin 终局等待（确定性条件，不靠固定延时）。
        for _ in range(20_000):
            if stream_request.request_id in service._final_wait_request_ids:  # type: ignore[attr-defined]
                break
            await asyncio.sleep(0)
        started = asyncio.get_running_loop().time()
        task.cancel()
        try:
            await task
        except asyncio.CancelledError:
            pass
        elapsed = int((asyncio.get_running_loop().time() - started) * 1000)
        retained = len(service._owned_tasks)  # type: ignore[attr-defined]
        return collected, budget.snapshot().closed_reason, elapsed, retained

    return asyncio.run(drive())


def test_external_cancel_during_pin_final_wait_closes_own_budget() -> None:
    """最终等待期间外部取消：幂等关闭同一预算、零成功正文、有界收口。"""
    events, closed_reason, elapsed_ms, _retained = _cancel_during_pin_wait(
        swallow_cancel=False
    )

    assert closed_reason == "closed", closed_reason
    assert [e for e in events if e["type"] == "completed"] == []
    assert "取消窗口正文" not in json.dumps(events, ensure_ascii=False)
    assert elapsed_ms < 5_000, elapsed_ms


def test_external_cancel_with_cancel_swallowing_dependency_is_bounded() -> None:
    """依赖吞取消：收口仍有界、任务留在册、零成功正文。"""
    events, closed_reason, elapsed_ms, retained = _cancel_during_pin_wait(
        swallow_cancel=True
    )

    assert closed_reason == "closed"
    assert [e for e in events if e["type"] == "completed"] == []
    assert elapsed_ms < 5_000, elapsed_ms
    assert retained >= 1, retained


def test_internal_deadline_stays_deadline_not_budget_closed() -> None:
    """内部到期与外部取消区分：正常内部到期仍是 deadline_reached。"""
    from test_dual_path_simple_workflow import _Clock, _budget, _harness, _candidate_payload, _json, _response, _run, _scripted, _workflow

    clock = _Clock(0.0)
    budget = _budget(clock=clock, deadline=1_000.0)
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="内部到期正文")))),
        budget=budget,
        clock=clock,
        run_id=UUID(RUN_UUID),
    )
    binding = DualPathRunBinding(
        run_id=harness.run_id,
        answer_mode="concise",
        budget=budget,
        executor=harness.executor,
    )

    async def runner(request, recorder, vision_analysis):
        clock.value = 2_000.0  # 领域等待期间越过截止点
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    events = asyncio.run(_collect(service, _request()))
    assert [e for e in events if e["type"] == "completed"] == []
    assert any(e.get("code") == "deadline_reached" for e in events), events


class _PerRequestPin:
    """按请求编号分别登记的 Pin 检测：每个请求各自停在终局等待并可单独放行。"""

    def __init__(self) -> None:
        self.entered: dict[str, asyncio.Event] = {}
        self.release: dict[str, asyncio.Event] = {}

    async def assess(self, request):
        rid = request.request_id
        self.entered.setdefault(rid, asyncio.Event()).set()
        await self.release.setdefault(rid, asyncio.Event()).wait()
        return None


def _two_request_isolation(cancel_first: bool) -> tuple[dict, dict]:
    """两个并发请求共用同一服务实例，取消其一不得影响另一个。

    返回（A 的观测, B 的观测）：预算 closed_reason、完成帧数与正文。
    """
    from test_dual_path_simple_workflow import (
        _candidate_payload,
        _harness,
        _json,
        _response,
        _run,
        _scripted,
        _workflow,
    )

    run_a = "c0ffee00-0000-4000-8000-0000000000a1"
    run_b = "c0ffee00-0000-4000-8000-0000000000b1"

    harness_a = _simple_harness("运行 A 正文", run_id=UUID(run_a))
    harness_b = _simple_harness("运行 B 正文", run_id=UUID(run_b))
    binding_a = DualPathRunBinding(
        run_id=harness_a.run_id, answer_mode="concise",
        budget=harness_a.budget, executor=harness_a.executor,
    )
    binding_b = DualPathRunBinding(
        run_id=harness_b.run_id, answer_mode="concise",
        budget=harness_b.budget, executor=harness_b.executor,
    )
    request_a = _request(run_id=run_a)
    request_b = _request(run_id=run_b, request_id="req-dual-b")

    async def runner(request, recorder, vision_analysis):
        harness = harness_a if str(request.run_id) == run_a else harness_b
        return await _run(_workflow(harness, mode="concise"))

    class _PerRequestExecutor:
        def __init__(self) -> None:
            self._a = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding_a))
            self._b = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding_b))

        def __call__(self, request):
            inner = self._a if str(request.run_id) == run_a else self._b
            return inner(request)

        def begin_dual_path_request(self, request):
            inner = self._a if str(request.run_id) == run_a else self._b
            return inner.begin_dual_path_request(request)

    pin = _PerRequestPin()
    service = RuntimeStreamService(
        _PerRequestExecutor(),
        pin_drift_detector=pin,
        pin_drift_final_wait_seconds=10.0,
    )

    async def drive():
        events = {"a": [], "b": []}
        first = run_a if cancel_first else run_b
        second = run_b if cancel_first else run_a

        async def consume(rid, key, request):
            async for line in service.stream(request):
                events[key].append(json.loads(line))

        task_a = asyncio.ensure_future(consume(run_a, "a", request_a))
        task_b = asyncio.ensure_future(consume(run_b, "b", request_b))

        # 两个请求都真正停在 Pin 终局等待（确定性条件）。
        for _ in range(40_000):
            if {run_a, run_b} <= service._final_wait_request_ids:  # type: ignore[attr-defined]
                break
            await asyncio.sleep(0)

        cancelled = task_a if first == run_a else task_b
        cancelled.cancel()
        try:
            await cancelled
        except asyncio.CancelledError:
            pass
        # 放行另一个请求的 Pin 等待：它照常发布。
        second_request = request_b if first == run_a else request_a
        pin.release[second_request.request_id].set()
        await (task_b if first == run_a else task_a)

        return events

    events = asyncio.run(drive())
    observed = {}
    for key, harness in (("a", harness_a), ("b", harness_b)):
        observed[key] = {
            "closed_reason": harness.budget.snapshot().closed_reason,
            "done": [e for e in events[key] if e["type"] == "completed"],
            "errors": [e.get("code") for e in events[key] if e["type"] == "error"],
            "charged": harness.budget.snapshot().charged_tokens,
        }
    return observed["a"], observed["b"]


def test_concurrent_cancel_of_a_closes_only_a() -> None:
    """A、B 共用同一服务：取消 A 只关闭 A 的预算，B 照常发布且计量不受污染。"""
    a, b = _two_request_isolation(cancel_first=True)

    assert a["closed_reason"] == "closed", a
    assert b["closed_reason"] is None, b
    assert a["done"] == [], a
    assert len(b["done"]) == 1, b
    assert b["done"][0]["output"]["body"] == "运行 B 正文"
    assert b["charged"] == 15, b


def test_concurrent_cancel_of_b_closes_only_b() -> None:
    """对称：取消 B 只关闭 B 的预算，A 照常发布。"""
    a, b = _two_request_isolation(cancel_first=False)

    assert b["closed_reason"] == "closed", b
    assert a["closed_reason"] is None, a
    assert b["done"] == [], b
    assert len(a["done"]) == 1, a
    assert a["done"][0]["output"]["body"] == "运行 A 正文"
    assert a["charged"] == 15, a


def test_cancel_without_own_entry_does_not_touch_previous_run_budget() -> None:
    """连续请求：后一个请求没有自己的取消入口时，不得借用上一次运行的入口。"""
    from test_dual_path_simple_workflow import _run, _workflow

    harness = _simple_harness("上一个请求正文")
    binding = _simple_binding(harness)
    first_request = _request()

    async def runner(request, recorder, vision_analysis):
        return await _run(_workflow(harness, mode="concise"))

    # 第二个请求使用**独立**预算与执行器：取消它不得到波及第一个请求的预算。
    harness_second = _simple_harness("第二个请求正文", run_id=UUID("c0ffee00-0000-4000-8000-0000000000c2"))
    binding_second = DualPathRunBinding(
        run_id=harness_second.run_id,
        answer_mode="concise",
        budget=harness_second.budget,
        executor=harness_second.executor,
    )

    async def stalling_runner(request, recorder, vision_analysis):
        await asyncio.Event().wait()  # 永不交出结果：结果未签发

    class _SwitchingExecutor:
        def __init__(self) -> None:
            self._first = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
            self._second = RuntimeWorkflowExecutor(_dependencies(runner=stalling_runner, binding=binding_second))

        def __call__(self, request):
            inner = self._first if request.request_id == first_request.request_id else self._second
            return inner(request)

        def begin_dual_path_request(self, request):
            inner = self._first if request.request_id == first_request.request_id else self._second
            return inner.begin_dual_path_request(request)

    service = RuntimeStreamService(_SwitchingExecutor())

    async def drive():
        # 第一个请求正常发布。
        first_events = await _collect(service, first_request)
        assert [e for e in first_events if e["type"] == "completed"]

        # 第二个请求（自己的 run_id 与自己的预算）迟迟没有结果：
        # 取消它只能收口**它自己**，不得波及第一个请求的预算。
        second_request = _request(
            request_id="req-dual-second",
            run_id="c0ffee00-0000-4000-8000-0000000000c2",
        )
        task = asyncio.ensure_future(_collect(service, second_request))
        for _ in range(20_000):
            await asyncio.sleep(0)
            if service._owned_tasks:  # type: ignore[attr-defined]
                break
        task.cancel()
        try:
            await task
        except asyncio.CancelledError:
            pass
        return (
            harness.budget.snapshot().closed_reason,
            harness_second.budget.snapshot().closed_reason,
        )

    first_closed, second_closed = asyncio.run(drive())
    # 第一个请求的预算没有被第二个请求的取消波及；第二个按终止规则收口。
    assert first_closed is None, first_closed
    assert second_closed == "closed", second_closed


def test_cancel_and_guard_failure_revoke_release_immediately() -> None:
    """取消与发布前复核失败：立即撤销签发资格（保留引用，不等 GC）。"""
    from agent.dual_path import simple_workflow as simple_module

    def run_case(*, cancel: bool) -> tuple[bool, bool]:
        harness = _simple_harness("撤销资格正文")
        binding = _simple_binding(harness)
        captured: list[object] = []
        released = asyncio.Event()

        class _PendingPin:
            async def assess(self, request):
                await released.wait()
                await asyncio.Event().wait()
                return None

        async def runner(request, recorder, vision_analysis):
            from test_dual_path_simple_workflow import _run, _workflow

            result = await _run(_workflow(harness, mode="concise"))
            captured.append(result)
            released.set()
            return result

        if cancel:
            executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
            service = RuntimeStreamService(
                executor, pin_drift_detector=_PendingPin(), pin_drift_final_wait_seconds=10.0
            )
        else:
            # 发布前复核失败路径：把预算在释放后关闭。
            async def closing_runner(request, recorder, vision_analysis):
                result = await runner(request, recorder, vision_analysis)
                harness.budget.close()
                return result

            executor = RuntimeWorkflowExecutor(_dependencies(runner=closing_runner, binding=binding))
            service = RuntimeStreamService(executor)

        async def drive():
            task = asyncio.ensure_future(_collect(service, _request()))
            if cancel:
                for _ in range(20_000):
                    if service._final_wait_request_ids:  # type: ignore[attr-defined]
                        break
                    await asyncio.sleep(0)
                task.cancel()
                try:
                    await task
                except asyncio.CancelledError:
                    pass
            else:
                await task

        asyncio.run(drive())
        release_binding = captured[0].binding
        # 引用仍在（未等 GC），资格已撤销。
        return (
            release_binding is not None,
            simple_module.is_issued_release(release_binding),
        )

    kept_cancel, issued_cancel = run_case(cancel=True)
    assert kept_cancel is True
    assert issued_cancel is False

    kept_guard, issued_guard = run_case(cancel=False)
    assert kept_guard is True
    assert issued_guard is False


def _issued_then_stalled_setup(step_count: int = 40):
    """签发后停在步骤交付窗口的装置：返回（service, request, harness, captured）。"""
    from test_dual_path_simple_workflow import _run, _workflow

    harness = _simple_harness("窗口正文")
    binding = _simple_binding(harness)
    captured: list[object] = []
    released = asyncio.Event()

    async def runner(request, recorder, vision_analysis):
        result = await _run(_workflow(harness, mode="concise"))
        for index in range(step_count):
            recorder.record(
                role="solver",
                stage="calculating",
                status="succeeded",
                evidence_refs=(f"calc.evidence:{index + 1}",),
            )
        captured.append(result)
        released.set()
        return result

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    return executor, harness, binding, captured, released


def _settled_after(coro_factory, request, *, cancel_after_items=None) -> tuple[list[dict], object]:
    """驱动流服务到指定窗口后取消；返回（已收事件, 捕获的领域结果）。"""
    executor, harness, binding, captured, released = coro_factory()

    async def drive():
        events: list[dict] = []

        async def consume():
            async for line in service.stream(request):
                events.append(json.loads(line))

        task = asyncio.ensure_future(consume())
        await released.wait()  # 真实屏障：领域结果已签发
        if cancel_after_items is not None:
            for _ in range(20_000):
                if len(events) >= cancel_after_items:
                    break
                await asyncio.sleep(0)
        else:
            for _ in range(20_000):
                await asyncio.sleep(0)
        task.cancel()
        try:
            await task
        except asyncio.CancelledError:
            pass
        return events

    service = RuntimeStreamService(executor)
    events = asyncio.run(drive())
    return events, captured[0] if captured else None, harness


def test_cancel_after_issuance_before_delivery_revokes() -> None:
    """签发后、主结果交付前取消：资格失效、预算关闭、再次桥接被拒。"""
    from agent.dual_path import simple_workflow as simple_module

    events, domain_result, harness = _settled_after(
        _issued_then_stalled_setup, _request(), cancel_after_items=5
    )

    assert domain_result is not None
    binding = domain_result.binding
    assert binding is not None
    # 保留强引用：资格已失效，未等 GC。
    assert simple_module.is_issued_release(binding) is False
    # 本请求预算由终止性收口关闭（成功路径不会关闭）。
    assert harness.budget.snapshot().closed_reason == "closed"
    assert [e for e in events if e["type"] == "completed"] == []


def test_aclose_after_issuance_before_delivery_revokes() -> None:
    """提前关闭（aclose/GeneratorExit）：只收口本请求并撤销资格。"""
    from agent.dual_path import simple_workflow as simple_module

    executor, harness, binding, captured, released = _issued_then_stalled_setup()

    async def drive():
        from test_dual_path_simple_workflow import _run, _workflow

        service = RuntimeStreamService(executor)
        gen = service.stream(_request())
        # 消费少量事件后主动关闭生成器（模拟调用方提前放弃）。
        taken = 0
        async for _line in gen:
            taken += 1
            if taken >= 3:
                break
        await gen.aclose()
        return taken

    asyncio.run(drive())
    assert captured, "领域结果应已签发"
    assert simple_module.is_issued_release(captured[0].binding) is False
    assert harness.budget.snapshot().closed_reason == "closed"


def test_deadline_in_delivery_window_revokes() -> None:
    """交付窗口内截止：原终态可见（deadline_reached），资格失效、零正文。"""
    from agent.dual_path import simple_workflow as simple_module
    from test_dual_path_simple_workflow import _Clock, _budget, _harness, _candidate_payload, _json, _response, _run, _scripted, _workflow

    clock = _Clock(0.0)
    budget = _budget(clock=clock, deadline=1_000.0)
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="窗口截止正文")))),
        budget=budget,
        clock=clock,
        run_id=UUID(RUN_UUID),
    )
    binding = DualPathRunBinding(
        run_id=harness.run_id, answer_mode="concise", budget=budget, executor=harness.executor
    )
    captured: list[object] = []

    async def runner(request, recorder, vision_analysis):
        result = await _run(_workflow(harness, mode="concise"))
        captured.append(result)
        clock.value = 2_000.0  # 交付窗口内越过截止点
        return result

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)
    events = asyncio.run(_collect(service, _request()))

    assert [e for e in events if e["type"] == "completed"] == []
    assert any(e.get("code") == "deadline_reached" for e in events), events
    assert simple_module.is_issued_release(captured[0].binding) is False


def test_step_conversion_failure_revokes_and_surfaces_original_fault() -> None:
    """步骤转换失败：原故障可见，已签发资格立即失效。"""
    from agent.dual_path import simple_workflow as simple_module
    from services.dual_path_runtime_bridge import StepRecorder
    from test_dual_path_simple_workflow import _run, _workflow

    harness = _simple_harness("步骤转换正文")
    binding = _simple_binding(harness)
    captured: list[object] = []
    original = StepRecorder.to_protocol_steps

    def failing(self):  # type: ignore[no-untyped-def]
        raise RuntimeError("SENSITIVE-STEP-MARKER")

    StepRecorder.to_protocol_steps = failing  # type: ignore[method-assign]
    try:

        async def runner(request, recorder, vision_analysis):
            result = await _run(_workflow(harness, mode="concise"))
            recorder.record(role="solver", stage="calculating", status="succeeded")
            captured.append(result)
            return result

        executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
        service = RuntimeStreamService(executor)
        events = asyncio.run(_collect(service, _request()))
    finally:
        StepRecorder.to_protocol_steps = original  # type: ignore[method-assign]

    # 原故障可见（受控运行错误），且零成功正文。
    assert [e for e in events if e["type"] == "completed"] == []
    assert any(e["type"] == "error" for e in events), events
    assert captured and simple_module.is_issued_release(captured[0].binding) is False


def test_runner_swallows_cancel_late_result_is_only_reclaimed() -> None:
    """运行器吞取消后迟到返回：停止时登记准确，迟到后零新增桥接/步骤/行动。"""
    from services.dual_path_runtime_bridge import StepRecorder
    from test_dual_path_simple_workflow import _run, _workflow

    harness = _simple_harness("吞取消正文")
    binding = _simple_binding(harness)
    import services.runtime_executor as executor_module

    late: list[int] = []
    bridge_calls: list[int] = []
    original_build = executor_module.build_main_result

    def counting_build(*args, **kwargs):  # type: ignore[no-untyped-def]
        bridge_calls.append(1)
        return original_build(*args, **kwargs)

    executor_module.build_main_result = counting_build  # type: ignore[assignment]
    step_calls: list[int] = []
    original_steps = StepRecorder.to_protocol_steps

    def counting_steps(self):  # type: ignore[no-untyped-def]
        step_calls.append(1)
        return original_steps(self)

    StepRecorder.to_protocol_steps = counting_steps  # type: ignore[method-assign]

    async def runner(request, recorder, vision_analysis):
        recorder.record(role="solver", stage="calculating", status="succeeded")
        release = await _run(_workflow(harness, mode="concise"))
        try:
            await asyncio.Event().wait()
        except asyncio.CancelledError:
            pass  # 吞掉第一次取消
        late.append(1)
        return release

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    async def drive():
        events: list[dict] = []

        async def consume():
            async for line in service.stream(_request()):
                events.append(json.loads(line))

        task = asyncio.ensure_future(consume())
        for _ in range(20_000):
            if step_calls:
                break
            await asyncio.sleep(0)
        task.cancel()
        try:
            await task
        except asyncio.CancelledError:
            pass
        steps_at_stop = len(step_calls)
        retained = len(service._owned_tasks)  # type: ignore[attr-defined]
        # 再给迟到结果充分的调度机会。
        for _ in range(2_000):
            await asyncio.sleep(0)
        return events, steps_at_stop, len(step_calls), retained, len(late)

    try:
        events, steps_at_stop, steps_after, retained, late_count = asyncio.run(drive())
    finally:
        StepRecorder.to_protocol_steps = original_steps  # type: ignore[method-assign]
        executor_module.build_main_result = original_build  # type: ignore[assignment]

    assert late_count == 1  # 运行器确实吞取消后迟到返回
    assert steps_after == steps_at_stop  # 迟到后零新增步骤转换
    assert bridge_calls == []  # 迟到后零新增桥接
    assert [e for e in events if e["type"] == "completed"] == []
    assert retained >= 0


def test_executor_step_conversion_failure_revokes_directly() -> None:
    """直接驱动执行器（不经流服务）：步骤转换失败立即撤销已签发资格。"""
    from agent.dual_path import simple_workflow as simple_module
    from services.dual_path_runtime_bridge import StepRecorder

    harness = _simple_harness("直接驱动正文")
    binding = _simple_binding(harness)
    captured: list[object] = []
    original = StepRecorder.to_protocol_steps

    def failing(self):  # type: ignore[no-untyped-def]
        raise RuntimeError("SENSITIVE-STEP-MARKER")

    StepRecorder.to_protocol_steps = failing  # type: ignore[method-assign]
    try:

        async def runner(request, recorder, vision_analysis):
            from test_dual_path_simple_workflow import _run, _workflow

            result = await _run(_workflow(harness, mode="concise"))
            captured.append(result)
            return result

        executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))

        async def drive():
            with pytest.raises(RuntimeError):
                async for _item in executor(_request()):
                    pass

        asyncio.run(drive())
    finally:
        StepRecorder.to_protocol_steps = original  # type: ignore[method-assign]

    assert captured, "领域结果应已签发"
    assert simple_module.is_issued_release(captured[0].binding) is False


def test_bridge_broadens_revocation_to_all_failures() -> None:
    """桥接读取真实绑定时的预算/调用层错误：原错误保留、资格失效。"""
    from agent.dual_path import simple_workflow as simple_module
    from agent.dual_path.budget import RunBudgetError

    from services.dual_path_runtime_bridge import build_main_result

    harness = _simple_harness("绑定读取失败正文")
    from test_dual_path_simple_workflow import _run as _sw_run, _workflow as _sw_workflow
    result = asyncio.run(_sw_run(_sw_workflow(harness, mode="concise")))
    binding = result.binding
    assert binding is not None

    class _ClosedExecutor:
        @property
        def observation_diagnostics(self):
            # 属性访问即抛：读取真实绑定/预算身份时的 RunBudgetError，
            # 不是桥接固定码，必须仍然撤销且原错误保留。
            raise RunBudgetError("运行预算已关闭", code="budget_closed")

    closed_executor = _ClosedExecutor()
    object.__setattr__(binding, "executor", closed_executor)

    with pytest.raises(RunBudgetError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=result,
            binding=DualPathRunBinding(
                run_id=harness.run_id,
                answer_mode="concise",
                budget=harness.budget,
                executor=closed_executor,
            ),
        )
    assert error.value.code == "budget_closed"  # 原错误与固定码保留
    assert simple_module.is_issued_release(binding) is False


def test_revocation_failure_does_not_mask_primary_fault() -> None:
    """撤销函数故障注入：原拒绝码不被覆盖，且如实登记固定诊断。"""
    import services.dual_path_runtime_bridge as bridge_module

    from services.dual_path_runtime_bridge import build_main_result

    harness = _simple_harness("撤销故障正文")
    from test_dual_path_simple_workflow import _run as _sw_run, _workflow as _sw_workflow
    result = asyncio.run(_sw_run(_sw_workflow(harness, mode="concise")))
    object.__setattr__(result.candidate, "content", "被篡改")

    original = bridge_module.revoke_release

    def failing(_result):  # type: ignore[no-untyped-def]
        raise RuntimeError("SENSITIVE-REVOKE-MARKER")

    bridge_module.revoke_release = failing
    try:
        with pytest.raises(DualPathBridgeError) as error:
            build_main_result(
                request=_request(answer_mode="concise"),
                result=result,
                binding=_simple_binding(harness),
            )
    finally:
        bridge_module.revoke_release = original

    assert error.value.code == "dual_path_release_mismatch"
    assert "bridge_revoke_failed" in bridge_module.revocation_diagnostics()


def test_successful_delivery_then_close_is_not_treated_as_failure() -> None:
    """正常成功后关闭：不得误判为失败收口（预算保持开启）。"""
    from test_dual_path_simple_workflow import _run, _workflow

    harness = _simple_harness("成功关闭正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)
    events = asyncio.run(_collect(service, _request()))

    assert events[-1]["type"] == "completed"
    # 成功终帧交付后的正常关闭不触发终止性收口。
    assert harness.budget.snapshot().closed_reason is None


def test_legacy_and_non_sufficient_paths_are_not_settled() -> None:
    """legacy 与图片非充分提前结束不被新收口误伤（预算保持开启）。"""
    from test_dual_path_simple_workflow import _run, _workflow

    # legacy（非 dual_path）请求：不进入双路径分支。
    harness = _simple_harness("legacy 正文")
    binding = _simple_binding(harness)
    called: list[int] = []

    async def runner(request, recorder, vision_analysis):  # pragma: no cover
        called.append(1)
        raise AssertionError("legacy 不应进入双路径运行器")

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)
    asyncio.run(_collect(service, _request(execution_selection=None, answer_mode="auto")))
    assert called == []
    assert harness.budget.snapshot().closed_reason is None

    # 图片非充分：提前结束，不签发、不撤销、不关闭预算。
    _events, _vision_calls, runner_calls = _image_run("needs_clarification")
    assert runner_calls == []


def test_legal_release_still_publishes() -> None:
    from test_dual_path_simple_workflow import _run, _workflow

    harness = _simple_harness("合法发布正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        recorder.record(role="simple_generator", stage="generating_candidate", status="succeeded")
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    events = asyncio.run(_collect(service, _request()))
    assert events[-1]["type"] == "completed"
    assert events[-1]["output"]["body"] == "合法发布正文"


# ---------------------------------------------------------------------------
# 有界收口
# ---------------------------------------------------------------------------


def test_stream_teardown_is_bounded_with_foreign_cancellation() -> None:
    """吞掉取消的依赖不得拖住关闭：收口在有界等待内返回。"""
    harness = _simple_harness("收口正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        from test_dual_path_simple_workflow import _run, _workflow

        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)
    service._event_queue_size = 1  # type: ignore[attr-defined]

    async def drive() -> int:
        count = 0
        started = asyncio.get_running_loop().time()
        async for line in service.stream(_request()):
            count += 1
            if count == 2:
                # 中途停止消费：收口必须立即返回，不无界等待生产任务。
                break
        return int((asyncio.get_running_loop().time() - started) * 1000)

    elapsed_ms = asyncio.run(drive())
    assert elapsed_ms < 5000, elapsed_ms


def test_stream_first_cancel_and_second_cancel_during_teardown() -> None:
    """首次取消与收口期间再次取消都必须在有界时间内收口。"""
    harness = _simple_harness("二次取消正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        from test_dual_path_simple_workflow import _run, _workflow

        recorder.record(role="simple_generator", stage="generating_candidate", status="succeeded")
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    async def drive() -> int:
        task = asyncio.ensure_future(_collect_async(service, _request()))
        await asyncio.sleep(0)
        task.cancel()
        started = asyncio.get_running_loop().time()
        with pytest.raises(asyncio.CancelledError):
            await task
        # 再次取消一次收口路径（幂等、有界）。
        task.cancel()
        return int((asyncio.get_running_loop().time() - started) * 1000)

    elapsed_ms = asyncio.run(drive())
    assert elapsed_ms < 5000, elapsed_ms


async def _collect_async(service: RuntimeStreamService, request: object) -> list[dict]:
    events: list[dict] = []
    async for line in service.stream(request):  # type: ignore[arg-type]
        events.append(json.loads(line))
    return events


# ---------------------------------------------------------------------------
# 图片三态提前结束
# ---------------------------------------------------------------------------


class _StubVisionService:
    def __init__(self, result: object) -> None:
        self.result = result
        self.calls = 0

    async def analyze(self, request: object) -> object:
        self.calls += 1
        return self.result


def _vision_result(status: str) -> object:
    from contracts.agent_runtime import AgentRuntimeVisionAnalysis
    from services.vision_analysis_service import VisionAnalysisResult

    base: dict[str, Any] = {
        "schema_version": "1",
        "status": status,
        "images": [
            {
                "id": IMAGE_ID,
                "ordinal": 1,
                "transcribed_text": "" if status == "needs_reupload" else "题目文本",
                "observations": [] if status == "needs_reupload" else [
                    {
                        "text": "一条观察",
                        "evidence_source": "explicit_text",
                        "confidence": 0.9,
                    }
                ],
                "quality_issues": [],
            }
        ],
    }
    if status == "sufficient":
        base["combined_problem_text"] = "题目文本"
    elif status == "needs_clarification":
        base["combined_problem_text"] = "题目文本"
        base["clarification_question"] = "请补充单位。"
        base["uncertainties"] = [{"description": "单位不明", "image_ids": [IMAGE_ID]}]
    else:
        base["reupload_reason"] = "图片模糊"
        base["uncertainties"] = [{"description": "看不清", "image_ids": [IMAGE_ID]}]

    return VisionAnalysisResult(
        analysis=AgentRuntimeVisionAnalysis.model_validate(base),
        model_name="vision-model.1",
        prompt_version="vision-prompt.1",
        persistence_schema_version="vision-analysis-v1",
        repaired=False,
    )


def _image_run(status: str) -> tuple[list[dict], int, list[int]]:
    harness = _simple_harness("充分图片的答案")
    binding = _simple_binding(harness)
    service_result = _vision_result(status)
    vision = _StubVisionService(service_result)
    runner_calls: list[int] = []

    async def runner(request, recorder, vision_analysis):
        from test_dual_path_simple_workflow import _run, _workflow

        runner_calls.append(1)
        recorder.record(role="simple_generator", stage="generating_candidate", status="succeeded")
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(
        _dependencies(runner=runner, binding=binding, vision_service=vision)
    )
    service = RuntimeStreamService(executor)
    events = asyncio.run(_collect(service, _image_request()))
    return events, vision.calls, runner_calls


def test_needs_clarification_ends_early_without_downstream_calls() -> None:
    events, vision_calls, runner_calls = _image_run("needs_clarification")
    kinds = [e["type"] for e in events]

    assert events[-1]["type"] == "completed"
    assert "output" not in events[-1]
    assert "vision_analysis" in kinds
    assert "step" not in kinds
    assert [e for e in events if e["type"] == "delta"] == []
    # 非充分状态零下游调用：执行器一次都不进双路径运行器。
    assert runner_calls == []
    assert vision_calls == 1


def test_needs_reupload_ends_early_without_downstream_calls() -> None:
    events, vision_calls, runner_calls = _image_run("needs_reupload")
    assert events[-1]["type"] == "completed"
    assert "output" not in events[-1]
    assert runner_calls == []
    assert vision_calls == 1


def test_sufficient_image_continues_to_release() -> None:
    events, vision_calls, runner_calls = _image_run("sufficient")
    assert runner_calls == [1]
    assert vision_calls == 1
    assert events[-1]["type"] == "completed"
    assert events[-1]["output"]["result_kind"] == "answer"


def test_main_result_frame_over_byte_budget_fails_controlled(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """真实编码帧超过单帧字节上限：受控失败、零答案回调、不截断正文。

    在正文合法（≤ 字符上限）的前提下收紧字节预算，验证超限分支真的接在
    真实编码结果上；正文本身不被截断，也不提高既有上限。
    """
    import contracts.agent_runtime as contract

    body = "中" * 5_000
    assert len(body) <= 100_000

    async def runner_unused(request, recorder, vision_analysis):  # pragma: no cover
        raise AssertionError("本用例直接给主结果载荷")

    harness = _simple_harness(body)
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        from test_dual_path_simple_workflow import _run, _workflow

        return await _run(_workflow(harness, mode="concise"))

    # 先把预算收到真实帧之下（真实帧 > 预算），再驱动正式流服务。
    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    probe = json.dumps(body, ensure_ascii=False)
    monkeypatch.setattr(
        contract, "MAX_MAIN_RESULT_FRAME_BYTES", len(probe.encode("utf-8")) + 50
    )

    events = asyncio.run(_collect(service, _request()))
    codes = [e.get("code") for e in events if e["type"] == "error"]
    assert codes == ["main_result_too_large"], events
    assert [e for e in events if e["type"] == "completed"] == []
    assert body not in json.dumps(events, ensure_ascii=False)


def test_text_only_dual_path_has_no_vision_event() -> None:
    harness = _simple_harness("纯文字答案")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        from test_dual_path_simple_workflow import _run, _workflow

        assert vision_analysis is None
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    events = asyncio.run(_collect(service, _request()))
    assert "vision_analysis" not in [e["type"] for e in events]
    assert events[-1]["type"] == "completed"


# ---------------------------------------------------------------------------
# 步骤 / 序列守卫（Python 侧请求范围）
# ---------------------------------------------------------------------------


def test_step_out_of_order_is_rejected_by_python_stream() -> None:
    harness = _simple_harness("序列正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        from test_dual_path_simple_workflow import _run, _workflow

        # 绕过 StepRecorder 的自动编号，手工构造逆序步骤载荷。
        recorder._steps.append(  # type: ignore[attr-defined]
            _raw_step(2)
        )
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    events = asyncio.run(_collect(service, _request()))
    assert any(e["type"] == "error" for e in events), events
    assert [e for e in events if e["type"] == "completed"] == []


def _raw_step(sequence: int):
    from services.dual_path_runtime_bridge import RecordedStep

    return RecordedStep(
        sequence=sequence,
        role="simple_generator",
        stage="generating_candidate",
        action=None,
        status="succeeded",
        duration_ms=None,
        code=None,
        evidence_refs=(),
    )


def _replay_service(items: list[object], request: AgentRuntimeRequest) -> list[dict]:
    def executor(_request):
        async def stream():
            for item in items:
                yield item

        return stream()

    service = RuntimeStreamService(executor)
    return asyncio.run(_collect(service, request))


def _release_main_result() -> object:
    from contracts.agent_runtime import AgentRuntimeMainResultOutput

    return RuntimeMainResult(
        result=AgentRuntimeMainResultOutput.model_validate(
            {
                "run_id": RUN_UUID,
                "result_kind": "answer",
                "answer_mode": "concise",
                "execution_path": "agent",
                "upgraded_from_simple": False,
                "candidate_generation": 1,
                "candidate_id": "c0ffee00-0000-4000-8000-0000000000ee",
                "check_strength": "semantic",
                "termination_reason": "answer_released",
                "body": "非法序列正文。",
                "protocol_version": "1.5",
            }
        )
    )


def _review_completion() -> object:
    from contracts.agent_runtime import AgentRuntimeReviewGenerationOutput
    from services.runtime_stream_service import RuntimeStructuredCompletion

    return RuntimeStructuredCompletion(
        output=AgentRuntimeReviewGenerationOutput.model_validate(
            {
                "question": "题目",
                "standard_answer": "答案",
                "grading_rules": {"steps": []},
                "difficulty": "medium",
            }
        )
    )


def test_main_result_then_review_result_is_rejected() -> None:
    """主结果之后出现复习结构化结果：混合结果，必须拒绝。"""
    events = _replay_service(
        [_release_main_result(), _review_completion()],
        _request(),
    )
    assert [e for e in events if e["type"] == "completed"] == []
    assert any(e["type"] == "error" for e in events), events


def test_main_result_then_vision_result_is_rejected() -> None:
    """主结果之后出现视觉结果：带图请求必须先过视觉关卡。"""
    events = _replay_service(
        [_release_main_result(), _vision_result("sufficient")],
        _image_request(),
    )
    assert [e for e in events if e["type"] == "completed"] == []
    assert any(e["type"] == "error" for e in events), events


def test_main_result_then_non_sufficient_vision_is_rejected() -> None:
    """主结果之后出现非充分视觉结果：非充分与主结果不得并存。"""
    events = _replay_service(
        [_release_main_result(), _vision_result("needs_clarification")],
        _image_request(),
    )
    assert [e for e in events if e["type"] == "completed"] == []
    assert any(e["type"] == "error" for e in events), events


def test_real_tool_actions_map_to_lightweight_steps() -> None:
    """真实工具执行 → 轻量步骤：不手填步骤，观察由真实执行器发出。"""
    from agent.dual_path.types import ToolCallIntent
    from services.dual_path_runtime_bridge import StepRecorder, _TOOL_STAGE_BY_NAME

    harness = _simple_harness("工具行动正文")
    recorder = StepRecorder()
    harness.executor._on_action = recorder.record_action  # type: ignore[attr-defined]

    async def drive() -> None:
        # 真实计算工具（work → solver/calculating）。
        await harness.executor.execute(
            ToolCallIntent(
                tool_name="calculate",
                arguments={
                    "tasks": [
                        {
                            "operation": "simplify",
                            "expression": "2*x + 1",
                            "claimed_expression": "1 + 2*x",
                        }
                    ]
                },
            ),
            purpose="work",
        )
        # 真实计算工具（verification → checker/calculating）。
        await harness.executor.execute(
            ToolCallIntent(
                tool_name="calculate",
                arguments={"tasks": [{"operation": "simplify", "expression": "3*y"}]},
            ),
            purpose="verification",
        )

    asyncio.run(drive())

    steps = recorder.to_protocol_steps()
    assert len(steps) == 2, steps
    assert (steps[0].role, steps[0].stage, steps[0].action, steps[0].status) == (
        "solver",
        "calculating",
        "call_tool",
        "succeeded",
    )
    assert (steps[1].role, steps[1].stage, steps[1].action) == (
        "checker",
        "calculating",
        "call_tool",
    )
    assert steps[0].duration_ms is not None and steps[0].duration_ms >= 0
    assert steps[0].evidence_refs, steps[0]

    # 六个受控工具名的阶段映射是封闭表（记忆检索/Skill/课程检索/图片观察）。
    assert _TOOL_STAGE_BY_NAME == {
        "calculate": "calculating",
        "observe_image": "observing_image",
        "memory_search": "retrieving",
        "memory_detail": "retrieving",
        "course_search": "retrieving",
        "load_skill": "retrieving",
    }


def _observed_executor(*, recorder, **dependencies: object):
    """用**公开构造入口**接上行动观察的受控执行器（不碰私有字段）。"""
    from agent.dual_path.tool_executor import ReadOnlyToolExecutor, ToolDependencies
    from test_dual_path_tool_executor import _budget as _tt_budget, _context as _tt_context

    context = dependencies.pop("context", None) or _tt_context()
    budget = dependencies.pop("budget", None) or _tt_budget()
    executor = ReadOnlyToolExecutor(
        context=context,
        budget=budget,
        dependencies=ToolDependencies(**dependencies),
        on_action=recorder.record_action,
    )
    return executor, budget


def test_all_six_tools_execute_for_real_and_emit_steps() -> None:
    """六种工具分别经真实执行器执行，真实行动被映射成受控步骤。"""
    from agent.dual_path.types import ToolCallIntent
    from services.dual_path_runtime_bridge import StepRecorder
    from test_dual_path_tool_executor import (
        _FakeCourseDep,
        _FakeEmbedding,
        _ScriptedPool,
        _course_item,
        _event_row,
        _search_script,
    )

    cases: list[tuple[str, dict, str, str]] = []

    async def run_one(label, dependencies, intent, purpose="work"):
        recorder = StepRecorder()
        executor, budget = _observed_executor(recorder=recorder, **dependencies)
        observation = await executor.execute(intent, purpose=purpose)
        snapshot = budget.snapshot()
        steps = recorder.to_protocol_steps()
        return observation, steps, snapshot

    async def drive() -> list[tuple[str, object, tuple, object]]:
        results = []

        # calculate（work）
        results.append(("calculate", *await run_one(
            "calculate", {}, ToolCallIntent(tool_name="calculate", arguments={"tasks": [{"operation": "simplify", "expression": "2*x + 1"}]})
        )))
        # calculate（verification）
        results.append(("calculate_verification", *await run_one(
            "calculate", {}, ToolCallIntent(tool_name="calculate", arguments={"tasks": [{"operation": "simplify", "expression": "3*y"}]}), "verification"
        )))
        # load_skill
        from test_dual_path_tool_executor import RunSkillState
        from test_dual_path_tool_executor import _context as _tt_context

        skill_context = _tt_context()
        results.append(("load_skill", *await run_one(
            "load_skill",
            {"skill_state": RunSkillState(run_id=skill_context.run_id, path="simple_workflow"), "context": skill_context},
            ToolCallIntent(tool_name="load_skill", arguments={"skill_id": "algebra"}),
        )))
        # memory_search
        results.append(("memory_search", *await run_one(
            "memory_search",
            {"memory_pool": _ScriptedPool(_search_script(events=[_event_row()])), "embedding_dependency": _FakeEmbedding()},
            ToolCallIntent(tool_name="memory_search", arguments={"query": "求导方法"}),
        )))
        # memory_detail（真实三查询：事件行、来源行、范围行）
        from datetime import datetime, timezone

        memory_id = uuid4()
        conversation_id = uuid4()
        pool = _ScriptedPool(
            [
                (
                    "fetchrow",
                    {
                        "id": memory_id,
                        "summary": "一次求导练习",
                        "source_type": "main",
                        "source_id": uuid4(),
                        "conversation_id": conversation_id,
                        "source_agent_run_id": None,
                        "occurred_at": datetime(2026, 10, 7, tzinfo=timezone.utc),
                        "confidence": None,
                    },
                ),
                ("fetchrow", {"sequence_number": 2, "conversation_id": conversation_id}),
                (
                    "fetch",
                    [
                        {"role": "user", "sequence_number": 1, "content": "这道题怎么求导？"},
                        {"role": "assistant", "sequence_number": 2, "content": "先用幂函数法则。"},
                    ],
                ),
            ]
        )
        results.append(("memory_detail", *await run_one(
            "memory_detail",
            {"memory_pool": pool},
            ToolCallIntent(tool_name="memory_detail", arguments={"memory_id": str(memory_id)}),
        )))
        # course_search（授权范围由可信上下文给出）
        from test_dual_path_tool_executor import _context as _tt_ctx

        course_id = uuid4()
        results.append(("course_search", *await run_one(
            "course_search",
            {
                "course_search_dependency": _FakeCourseDep(items=(_course_item(course_id),)),
                "context": _tt_ctx(authorized_course_ids=frozenset({course_id})),
            },
            ToolCallIntent(
                tool_name="course_search",
                arguments={"query": "函数", "course_id": str(course_id)},
            ),
        )))
        # observe_image
        from test_dual_path_tool_executor import (
            _IMAGE_TARGET,
            _image_context,
            _image_directory,
            _image_reference,
            _observation_output,
        )
        from test_dual_path_tool_executor import _ImageStack

        reference = _image_reference(ordinal=1)
        directory = _image_directory((reference,))
        stack = _ImageStack(directory, vision_outputs=[_observation_output(reference)])
        executor = stack.executor(context=_image_context(directory))
        recorder = StepRecorder()
        executor._on_action = recorder.record_action  # type: ignore[attr-defined]
        observation = await executor.execute(
            ToolCallIntent(
                tool_name="observe_image",
                arguments={"image_ids": [str(reference.image_id)], "target": _IMAGE_TARGET},
            ),
            purpose="work",
        )
        results.append(("observe_image", observation, recorder.to_protocol_steps(), executor._budget.snapshot()))  # type: ignore[attr-defined]
        return results

    results = asyncio.run(drive())
    by_label = {label: (obs, steps, snap) for label, obs, steps, snap in results}

    expected_stage = {
        "calculate": "calculating",
        "calculate_verification": "calculating",
        "load_skill": "retrieving",
        "memory_search": "retrieving",
        "memory_detail": "retrieving",
        "course_search": "retrieving",
        "observe_image": "observing_image",
    }
    expected_role = {
        "calculate_verification": "checker",
    }

    for label, (observation, steps, snapshot) in by_label.items():
        assert observation.status == "ok", (label, observation.status, observation.code)
        assert observation.evidence_id, label
        assert len(steps) == 1, (label, steps)
        step = steps[0]
        assert step.role == expected_role.get(label, "solver"), label
        assert step.stage == expected_stage[label], label
        assert step.action == "call_tool", label
        assert step.status == "succeeded", label
        assert step.evidence_refs == (observation.evidence_id,), label
        assert step.duration_ms is not None and step.duration_ms >= 0, label
        # 真实预算增量：工具调用恰好一次；带嵌入的工具（记忆检索）会另计
        # 一次模型请求，其余工具不产生模型请求。
        assert snapshot.tool_calls_started == 1, label
        # 记忆检索（嵌入）与图片观察（视觉模型）各另计一次真实模型请求。
        expected_model_requests = 1 if label in ("memory_search", "observe_image") else 0
        assert snapshot.model_requests_started == expected_model_requests, label


def test_observation_uses_frozen_snapshot_not_mutable_intent() -> None:
    """执行期间修改原请求的工具名：真实执行、证据与步骤仍对应冻结请求。"""
    from agent.dual_path.types import ToolCallIntent
    from services.dual_path_runtime_bridge import StepRecorder
    from test_dual_path_tool_executor import _BlockedPool, _FakeEmbedding

    pool = _BlockedPool()
    recorder = StepRecorder()
    executor, _budget = _observed_executor(
        recorder=recorder, memory_pool=pool, embedding_dependency=_FakeEmbedding()
    )
    intent = ToolCallIntent(
        tool_name="memory_search", arguments={"query": "求导方法"}
    )

    async def drive():
        task = asyncio.ensure_future(executor.execute(intent, purpose="work"))
        for _ in range(200):
            if pool.calls:
                break
            await asyncio.sleep(0)
        # 执行已开始：把原请求对象原地改成别的工具。
        object.__setattr__(intent, "tool_name", "calculate")
        pool.release.set()
        return await task

    observation = asyncio.run(drive())

    assert observation.status == "ok"
    steps = recorder.to_protocol_steps()
    assert len(steps) == 1
    # 步骤来自**实际执行的冻结快照**：仍是记忆检索，而不是被改写的 calculate。
    assert steps[0].stage == "retrieving"
    assert steps[0].role == "solver"


def test_observation_failure_is_reported_and_blocks_success() -> None:
    """观察回调失败：工具事实不改写，但留下固定诊断且不得按成功发布。"""
    from agent.dual_path.types import ToolCallIntent
    from services.dual_path_runtime_bridge import build_main_result
    from services.dual_path_runtime_bridge import StepRecorder
    from test_dual_path_tool_executor import _FakeEmbedding, _ScriptedPool, _event_row, _search_script

    class _BrokenRecorder(StepRecorder):
        def record_action(self, fact):  # type: ignore[override]
            raise RuntimeError("SENSITIVE-CALLBACK-MARKER")

    recorder = _BrokenRecorder()
    executor, _budget = _observed_executor(
        recorder=recorder,
        memory_pool=_ScriptedPool(_search_script(events=[_event_row()])),
        embedding_dependency=_FakeEmbedding(),
    )

    async def drive():
        return await executor.execute(
            ToolCallIntent(tool_name="memory_search", arguments={"query": "求导"}),
            purpose="work",
        )

    observation = asyncio.run(drive())

    # 已经发生的计算事实不被改写。
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    # 固定、无正文的诊断（不含异常原文）。
    diagnostics = executor.observation_diagnostics()
    assert diagnostics == ("observation_callback_failed",)
    assert "SENSITIVE-CALLBACK-MARKER" not in repr(diagnostics)

    # 桥接按明确策略处理：观察不完整时失败关闭。
    from test_dual_path_simple_workflow import _run as _sw_run, _workflow as _sw_workflow

    harness = _simple_harness("观察失败正文")
    release = asyncio.run(_sw_run(_sw_workflow(harness, mode="concise")))
    object.__setattr__(release.binding, "executor", executor)
    with pytest.raises(DualPathBridgeError) as error:
        build_main_result(
            request=_request(answer_mode="concise"),
            result=release,
            binding=DualPathRunBinding(
                run_id=harness.run_id,
                answer_mode="concise",
                budget=harness.budget,
                executor=executor,
            ),
        )
    assert error.value.code == "dual_path_observation_incomplete"


def test_replayed_and_unobserved_paths_keep_facts() -> None:
    """重放观察仍带真实重放事实；未接观察的旧路径保持原行为。"""
    from agent.dual_path.types import ToolCallIntent
    from services.dual_path_runtime_bridge import RecordedStep
    from test_dual_path_tool_executor import _ScriptedPool

    facts: list[object] = []
    recorder = StepRecorder()
    original = recorder.record_action

    def _capture(fact):
        facts.append(fact)
        return original(fact)

    executor, _budget = _observed_executor(recorder=recorder, calculation_verifier=None)
    executor._on_action = _capture  # type: ignore[attr-defined]

    intent = ToolCallIntent(
        tool_name="calculate",
        arguments={"tasks": [{"operation": "simplify", "expression": "2*x"}]},
    )

    async def drive():
        first = await executor.execute(intent, purpose="work")
        second = await executor.execute(intent, purpose="work")
        return first, second

    first, second = asyncio.run(drive())
    assert first.status == "ok" and second.status == "ok"
    assert len(facts) == 2
    assert facts[0].replayed is False
    assert facts[1].replayed is True
    assert all(isinstance(step, RecordedStep) for step in recorder.steps)

    # 未接观察回调：不产生步骤、无诊断，行为与旧路径一致。
    plain = _observed_executor(recorder=StepRecorder())[0]
    plain._on_action = None  # type: ignore[attr-defined]

    async def drive_plain():
        return await plain.execute(intent, purpose="work")

    observation = asyncio.run(drive_plain())
    assert observation.status == "ok"
    assert plain.observation_diagnostics() == ()


def test_unknown_tool_action_is_not_turned_into_a_step() -> None:
    """不认识的行动形状直接忽略，绝不伪造一条步骤。"""
    from types import SimpleNamespace

    from services.dual_path_runtime_bridge import StepRecorder

    recorder = StepRecorder()
    assert recorder.record_action(SimpleNamespace(tool_name="bogus", purpose="work", status="ok")) is None
    assert recorder.record_action(object()) is None
    assert recorder.steps == ()


def test_main_result_and_step_item_types_are_distinct() -> None:
    recorder = StepRecorder()
    step = recorder.record(role="checker", stage="checking", status="succeeded")
    assert isinstance(RuntimeStep(step=recorder.to_protocol_steps()[0]), RuntimeStep)
    assert step.sequence == 1
    assert RuntimeMainResult is not None


@pytest.mark.parametrize("mode", ["side", "review_generate", "review_evaluate"])
def test_dual_path_selection_rejected_for_non_main(mode: str) -> None:
    payload = _request_payload(
        mode=mode,
        execution_selection="dual_path",
        message=(
            None
            if mode.startswith("review")
            else {"id": MESSAGE, "sequence_number": 1, "content": "追问"}
        ),
        context_policy=(
            None
            if mode.startswith("review")
            else {
                "before_sequence": 1,
                "history_turn_limit": 1,
                "memory_enabled": False,
            }
        ),
        side_thread_id=("c0ffee00-0000-4000-8000-0000000000f0" if mode == "side" else None),
        anchor_message_id=("c0ffee00-0000-4000-8000-0000000000f1" if mode == "side" else None),
        review_session_id=(
            "c0ffee00-0000-4000-8000-0000000000f2" if mode.startswith("review") else None
        ),
        review_item_id=(
            "c0ffee00-0000-4000-8000-0000000000f3" if mode.startswith("review") else None
        ),
    )
    with pytest.raises(Exception):
        AgentRuntimeRequest.model_validate(payload)


# ---------------------------------------------------------------------------
# 第八轮：请求范围收口入口的同步交接、身份核对与迟到撤销
# ---------------------------------------------------------------------------


def _first_frame_only(coro_factory, *, trigger: str):
    """消费者只取首个 progress 帧后按 trigger 收尾：生成器从未被继续取用。"""
    executor, harness, binding, captured, released = coro_factory()
    request = _request()

    async def drive():
        events: list[dict] = []
        service = RuntimeStreamService(executor)

        async def consume():
            gen = service.stream(request)
            try:
                async for line in gen:
                    events.append(json.loads(line))
                    break  # 只取首个 progress：生成器停在首个 yield，未再前进。
                # 生成器仍停在首个 yield：此时等待真实签发屏障。
                await released.wait()
            finally:
                await gen.aclose()

        task = asyncio.ensure_future(consume())
        for _ in range(40_000):
            if events:
                break
            await asyncio.sleep(0)
        await asyncio.wait_for(released.wait(), timeout=5.0)
        if trigger == "cancel":
            task.cancel()
        try:
            await task
        except asyncio.CancelledError:
            pass
        return events

    events = asyncio.run(drive())
    return harness, captured, events


def test_cancel_after_first_frame_settles_request() -> None:
    """只取首个 progress 即取消：入口已在副作用前登记，收口仍发生。"""
    from agent.dual_path import simple_workflow as simple_module

    harness, captured, events = _first_frame_only(
        _issued_then_stalled_setup, trigger="cancel"
    )
    assert captured, "领域结果应已签发"
    assert simple_module.is_issued_release(captured[0].binding) is False
    assert harness.budget.snapshot().closed_reason == "closed"
    assert [e for e in events if e["type"] == "completed"] == []


def test_aclose_after_first_frame_settles_request() -> None:
    """只取首个 progress 即 aclose：同上。"""
    from agent.dual_path import simple_workflow as simple_module

    harness, captured, events = _first_frame_only(
        _issued_then_stalled_setup, trigger="aclose"
    )
    assert captured, "领域结果应已签发"
    assert simple_module.is_issued_release(captured[0].binding) is False
    assert harness.budget.snapshot().closed_reason == "closed"
    assert [e for e in events if e["type"] == "completed"] == []


@pytest.mark.parametrize("field", ["run_id", "answer_mode"])
def test_binding_identity_mismatch_rejected_before_runner(field: str) -> None:
    """绑定身份与请求不符：固定受控拒绝、零运行器调用、不关闭错误绑定的预算。"""
    harness = _simple_harness("身份不符正文")
    binding = _simple_binding(harness)  # run_id == RUN_UUID，answer_mode == concise
    called: list[int] = []

    async def runner(request, recorder, vision_analysis):  # pragma: no cover
        called.append(1)
        raise AssertionError("身份不符时不得调用运行器")

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    overrides = {"run_id": str(uuid4())} if field == "run_id" else {"answer_mode": "auto"}
    events = asyncio.run(_collect(service, _request(**overrides)))

    assert called == [], "身份不符不得发生任何运行器调用"
    assert harness.budget.snapshot().closed_reason is None, "不得关闭错误绑定的预算"
    codes = [e.get("code") for e in events if e["type"] == "error"]
    assert codes == ["dual_path_binding_mismatch"], events


def test_repeated_handoff_for_same_run_is_rejected() -> None:
    """同一运行的入口不得被重复登记静默覆盖。"""
    harness = _simple_harness("重复交接正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):  # pragma: no cover
        raise AssertionError("重复交接测试不应运行")

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    first = executor.begin_dual_path_request(_request())
    assert first.run_id == UUID(RUN_UUID)

    with pytest.raises(Exception) as info:
        executor.begin_dual_path_request(_request())
    assert getattr(info.value, "code", None) == "dual_path_settler_already_handed_off"
    assert harness.budget.snapshot().closed_reason is None


# ---------------------------------------------------------------------------
# 第八轮 · 组二：运行器内部签发与迟到返回的真实撤销
# ---------------------------------------------------------------------------


def _issued_then_blocked_setup(*, controller: bool = False):
    """runner 真实签发后阻塞并吞掉取消；返回装置与可观察状态。"""
    if controller:
        from test_dual_path_revision_controller import (
            _approved_response,
            _controller,
            _loop,
            _run as _controller_run,
            _scripted,
        )

        harness = _controller_harness(
            solver_handler=_scripted(_response_of_candidate()),
            checker_handler=_scripted(_approved_response()),
        )
        binding = _controller_binding(harness)
        request = _request(answer_mode="auto")
    else:
        harness = _simple_harness("阻塞正文")
        binding = _simple_binding(harness)
        request = _request()

    captured: list[object] = []
    issued = asyncio.Event()
    release = asyncio.Event()
    swallowed: list[int] = []

    async def runner(request, recorder, vision_analysis):
        if controller:
            result = await _controller_run(_controller(harness, _loop(harness)))
        else:
            from test_dual_path_simple_workflow import _run, _workflow

            result = await _run(_workflow(harness, mode="concise"))
        captured.append(result)
        issued.set()
        while not release.is_set():
            try:
                await asyncio.wait_for(release.wait(), timeout=0.02)
            except asyncio.CancelledError:
                swallowed.append(1)
                continue
            except asyncio.TimeoutError:
                continue
        return result

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    return executor, harness, binding, captured, issued, release, swallowed, request


async def _blocked_observations(executor, request, captured, issued, release, swallowed):
    import services.runtime_executor as executor_module
    from agent.dual_path import revision_controller as controller_module
    from agent.dual_path import simple_workflow as simple_module

    service = RuntimeStreamService(executor)
    events: list[dict] = []
    bridge_calls: list[dict] = []

    original_build = executor_module.build_main_result

    def spy(**kwargs):
        bridge_calls.append(kwargs)
        return original_build(**kwargs)

    def _still_issued() -> bool:
        binding = captured[0].binding
        return simple_module.is_issued_release(
            binding
        ) or controller_module.is_issued_release(binding)

    executor_module.build_main_result = spy
    try:

        async def consume():
            gen = service.stream(request)
            try:
                async for line in gen:
                    events.append(json.loads(line))
            finally:
                await gen.aclose()

        task = asyncio.ensure_future(consume())
        for _ in range(40_000):
            if issued.is_set():
                break
            await asyncio.sleep(0)
        assert issued.is_set(), "运行器应已真实签发"

        task.cancel()
        try:
            await task
        except asyncio.CancelledError:
            pass
        task_cancelled = task.cancelled()

        # 有界收口已返回：此刻资格必须**立即**失效（不等 GC、不等迟到返回）。
        immediate_issued = _still_issued()
        immediate_bridge = len(bridge_calls)

        release.set()
        for _ in range(40_000):
            if not service._owned_tasks:  # type: ignore[attr-defined]
                break
            await asyncio.sleep(0.005)

        return {
            "task_cancelled": task_cancelled,
            "immediate_issued": immediate_issued,
            "immediate_bridge": immediate_bridge,
            "late_issued": _still_issued(),
            "late_bridge": len(bridge_calls),
            "owned": len(service._owned_tasks),  # type: ignore[attr-defined]
            "events": events,
            "swallowed": len(swallowed),
        }
    finally:
        executor_module.build_main_result = original_build


def test_issued_then_blocked_runner_revokes_immediately() -> None:
    """简化路径：签发后阻塞并吞取消——收口时立即撤销，迟到返回只回收。"""
    (
        executor,
        harness,
        _binding,
        captured,
        issued,
        release,
        swallowed,
        request,
    ) = _issued_then_blocked_setup()

    observed = asyncio.run(
        _blocked_observations(executor, request, captured, issued, release, swallowed)
    )

    assert captured, "运行器应已真实签发"
    assert observed["task_cancelled"] is True, "取消必须原样传播"
    assert observed["immediate_issued"] is False, "收口返回后资格必须立即失效"
    assert harness.budget.snapshot().closed_reason == "closed"
    assert observed["immediate_bridge"] == 0
    assert swallowed, "运行器应真的吞掉过取消"
    assert observed["late_issued"] is False, "迟到返回也必须撤销"
    assert observed["late_bridge"] == 0, "迟到结果不得桥接"
    assert observed["owned"] == 0, "迟到任务应在有界收口内退出"
    assert [e for e in observed["events"] if e["type"] == "completed"] == []


def test_issued_then_blocked_controller_revokes_immediately() -> None:
    """控制器路径：同上，证明共享机制对两条真实签发链都成立。"""
    (
        executor,
        harness,
        _binding,
        captured,
        issued,
        release,
        swallowed,
        request,
    ) = _issued_then_blocked_setup(controller=True)

    observed = asyncio.run(
        _blocked_observations(executor, request, captured, issued, release, swallowed)
    )

    assert captured, "控制器应已真实签发"
    assert observed["task_cancelled"] is True
    assert observed["immediate_issued"] is False
    assert harness.budget.snapshot().closed_reason == "closed"
    assert observed["late_issued"] is False
    assert observed["late_bridge"] == 0
    assert observed["owned"] == 0


def test_revocation_is_identity_scoped_across_layers() -> None:
    """共享机制对照：简化与控制器两条链都由同一按身份撤销覆盖，且不误伤他运行。"""
    import services.dual_path_runtime_bridge as bridge_module
    from agent.dual_path import revision_controller as controller_module
    from agent.dual_path import simple_workflow as simple_module
    from test_dual_path_revision_controller import (
        _approved_response,
        _controller,
        _loop,
        _run as _controller_run,
        _scripted,
    )
    from test_dual_path_simple_workflow import _run as _simple_run
    from test_dual_path_simple_workflow import _workflow as _simple_workflow

    simple_harness = _simple_harness("共享机制正文")
    simple_result = asyncio.run(
        _simple_run(_simple_workflow(simple_harness, mode="concise"))
    )
    simple_binding = simple_result.binding
    assert simple_module.is_issued_release(simple_binding) is True

    controller_harness = _controller_harness(
        solver_handler=_scripted(_response_of_candidate()),
        checker_handler=_scripted(_approved_response()),
    )
    controller_result = asyncio.run(
        _controller_run(_controller(controller_harness, _loop(controller_harness)))
    )
    controller_binding = controller_result.binding
    assert controller_module.is_issued_release(controller_binding) is True

    # 用**错误**预算做身份核对：不得撤销任何真实签发。
    bridge_module.revoke_run_issued_bindings(
        run_id=UUID(RUN_UUID),
        budget=object(),
        executor=simple_harness.executor,
    )
    assert simple_module.is_issued_release(simple_binding) is True

    bridge_module.revoke_run_issued_bindings(
        run_id=UUID(RUN_UUID),
        budget=simple_harness.budget,
        executor=simple_harness.executor,
    )
    assert simple_module.is_issued_release(simple_binding) is False

    bridge_module.revoke_run_issued_bindings(
        run_id=UUID(RUN_UUID),
        budget=controller_harness.budget,
        executor=controller_harness.executor,
    )
    assert controller_module.is_issued_release(controller_binding) is False


# ---------------------------------------------------------------------------
# 第八轮 · 组三：成功编码 / 错误编码 与 终帧交付 / 生成器耗尽
# ---------------------------------------------------------------------------


def test_first_completed_then_aclose_keeps_success_state() -> None:
    """收到首个 completed 立即 aclose：原预算保持正常成功状态，不得误判失败。"""
    from test_dual_path_simple_workflow import _run, _workflow

    harness = _simple_harness("首帧完成正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    async def drive():
        events: list[dict] = []
        gen = service.stream(_request())
        try:
            async for line in gen:
                events.append(json.loads(line))
                if events[-1]["type"] == "completed":
                    break
        finally:
            await gen.aclose()
        return events

    events = asyncio.run(drive())
    assert events[-1]["type"] == "completed"
    assert harness.budget.snapshot().closed_reason is None


def test_encode_completed_error_branch_settles_as_failure(monkeypatch) -> None:
    """**定向故障注入**：真实编码拒绝分支返回 error 时，必须走失败收口。

    注入点是对协作者 `main_result_frame_fits` 恒置 False，触发
    `_encode_completed` 内**真实**的 `main_result_too_large` 分支；
    这不是真实超限数据测试。
    """
    import services.runtime_stream_service as stream_module
    from agent.dual_path import simple_workflow as simple_module
    from test_dual_path_simple_workflow import _run, _workflow

    monkeypatch.setattr(stream_module, "main_result_frame_fits", lambda _encoded: False)

    harness = _simple_harness("编码拒绝正文")
    binding = _simple_binding(harness)
    captured: list[object] = []

    async def runner(request, recorder, vision_analysis):
        result = await _run(_workflow(harness, mode="concise"))
        captured.append(result)
        return result

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)
    events = asyncio.run(_collect(service, _request()))

    codes = [e.get("code") for e in events if e["type"] == "error"]
    assert codes == ["main_result_too_large"], events
    assert [e for e in events if e["type"] == "completed"] == []
    assert captured, "领域结果应已签发"
    assert simple_module.is_issued_release(captured[0].binding) is False
    assert harness.budget.snapshot().closed_reason == "closed"


# ---------------------------------------------------------------------------
# 第八轮 · 组四：收口自身失败不得覆盖主故障
# ---------------------------------------------------------------------------


def _break_revocation(monkeypatch, boom) -> None:
    """故障注入：让任意撤销入口抛错，模拟撤销链自身失败。"""
    import services.dual_path_runtime_bridge as bridge_module
    import services.runtime_executor as executor_module

    # 只故障注入**终止性撤销**入口；`retire_*_release` 不在此列——那是
    # 成功消费的正常退场路径，注入它会把正常发布也打坏。
    for module in (bridge_module, executor_module):
        for name in (
            "revoke_release",
            "revoke_release_quietly",
            "revoke_run_issued_bindings",
        ):
            if hasattr(module, name):
                monkeypatch.setattr(module, name, boom, raising=False)


def test_step_conversion_fault_survives_revocation_fault(monkeypatch) -> None:
    """步骤转换失败 + 撤销故障：原异常对象与固定码保留，收口失败只记安全诊断。"""
    import services.dual_path_runtime_bridge as bridge_module
    import services.runtime_executor as executor_module
    from test_dual_path_simple_workflow import _run, _workflow

    class _ConversionFault(RuntimeError):
        code = "step_conversion_failed"

    fault = _ConversionFault("步骤转换失败")

    def _boom(_result):
        raise RuntimeError("SENSITIVE-REVOKE-MARKER")

    monkeypatch.setattr(
        executor_module.StepRecorder,
        "to_protocol_steps",
        lambda self: (_ for _ in ()).throw(fault),
    )
    _break_revocation(monkeypatch, _boom)

    harness = _simple_harness("转换故障正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        return await _run(_workflow(harness, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))

    async def drain():
        async for _item in executor(_request()):
            pass

    with pytest.raises(_ConversionFault) as info:
        asyncio.run(drain())

    assert info.value is fault, "必须是**同一个**原异常对象"
    assert info.value.code == "step_conversion_failed"
    assert "revocation_failed" in bridge_module.revocation_diagnostics()


def test_publish_recheck_fault_survives_revocation_fault(monkeypatch) -> None:
    """发布复核失败 + 撤销故障：固定码保留为 budget_closed，收口不得掩盖。"""
    import services.dual_path_runtime_bridge as bridge_module
    from services.runtime_executor import RuntimeWorkflowExecutionError
    from test_dual_path_simple_workflow import _run, _workflow

    def _boom(_result):
        raise RuntimeError("SENSITIVE-REVOKE-MARKER")

    _break_revocation(monkeypatch, _boom)

    harness = _simple_harness("复核故障正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        result = await _run(_workflow(harness, mode="concise"))
        harness.budget.close()  # 交付窗口内关闭：触发真实发布复核拒绝
        return result

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))

    async def drain():
        async for _item in executor(_request()):
            pass

    with pytest.raises(RuntimeWorkflowExecutionError) as info:
        asyncio.run(drain())

    assert info.value.code == "budget_closed"
    assert "revocation_failed" in bridge_module.revocation_diagnostics()


def test_cancel_with_revocation_fault_preserves_cancellation(monkeypatch) -> None:
    """取消路径 + 撤销故障：取消原样传播，预算仍按终止规则收口。"""
    import services.dual_path_runtime_bridge as bridge_module
    from services.runtime_stream_service import terminal_settle_diagnostics

    def _boom(_result):
        raise RuntimeError("SENSITIVE-REVOKE-MARKER")

    _break_revocation(monkeypatch, _boom)

    (
        executor,
        harness,
        _binding,
        captured,
        issued,
        release,
        swallowed,
        request,
    ) = _issued_then_blocked_setup()

    before = terminal_settle_diagnostics()
    observed = asyncio.run(
        _blocked_observations(executor, request, captured, issued, release, swallowed)
    )

    assert observed["task_cancelled"] is True, "取消必须原样传播"
    assert harness.budget.snapshot().closed_reason == "closed"
    assert "revocation_failed" in bridge_module.revocation_diagnostics()
    # 收口钩子**自身**不得把异常抛到流服务：撤销失败必须在钩子内部被吸收
    # 成有界固定诊断，而不是逃逸到 `_run_terminal_hook`。
    assert terminal_settle_diagnostics() == before, "收口钩子抛异常逃逸到了流服务"


# ---------------------------------------------------------------------------
# 第九轮 · 一：同步入口必须核对**真实执行器绑定**（不只检查非空）
# ---------------------------------------------------------------------------

OTHER_RUN_UUID = "c0ffee00-0000-4000-8000-0000000000b2"


def _two_runs():
    """两个独立真实运行：A 为被测运行；B 已真实签发（用于证明不误伤他运行）。"""
    from test_dual_path_simple_workflow import _run, _workflow

    harness_a = _simple_harness("A 运行正文", run_id=UUID(RUN_UUID))
    harness_b = _simple_harness("B 运行正文", run_id=UUID(OTHER_RUN_UUID))
    b_result = asyncio.run(_run(_workflow(harness_b, mode="concise")))
    return harness_a, harness_b, b_result


def _binding_from(harness, *, run_id=None, budget=None, executor=None):
    return DualPathRunBinding(
        run_id=run_id if run_id is not None else harness.run_id,
        answer_mode="concise",
        budget=budget if budget is not None else harness.budget,
        executor=executor if executor is not None else harness.executor,
    )


def _rejection_observations(binding, harness_a, harness_b, b_result):
    """用给定绑定发起一次请求，回收：错误码、运行器调用、两份预算、B 的资格。"""
    import services.runtime_executor as executor_module
    from agent.dual_path import simple_workflow as simple_module

    called: list[int] = []

    async def runner(request, recorder, vision_analysis):  # pragma: no cover
        called.append(1)
        raise AssertionError("绑定预检不通过时不得调用运行器")

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)
    events = asyncio.run(_collect(service, _request()))

    return {
        "codes": [e.get("code") for e in events if e["type"] == "error"],
        "completed": [e for e in events if e["type"] == "completed"],
        "called": list(called),
        "a_closed": harness_a.budget.snapshot().closed_reason,
        "b_closed": harness_b.budget.snapshot().closed_reason,
        "b_issued": simple_module.is_issued_release(b_result.binding),
        "kinds": [e["type"] for e in events],
    }


def _assert_rejected(observed, code: str) -> None:
    assert observed["called"] == [], "绑定预检不通过时零运行器调用"
    assert observed["a_closed"] is None, "不得关闭被测运行的预算"
    assert observed["b_closed"] is None, "不得关闭他运行的预算"
    assert observed["b_issued"] is True, "不得撤销他运行的真实资格"
    assert observed["completed"] == [], "拒绝路径零 completed"
    assert observed["codes"] == [code], observed


def test_foreign_budget_with_own_executor_rejected_before_runner() -> None:
    """A 执行器 ＋ B 预算拼接：必须在启动运行器之前固定拒绝。"""
    harness_a, harness_b, b_result = _two_runs()
    binding = _binding_from(harness_a, budget=harness_b.budget)

    observed = _rejection_observations(binding, harness_a, harness_b, b_result)
    _assert_rejected(observed, "dual_path_binding_mismatch")


def test_foreign_executor_with_own_budget_rejected_before_runner() -> None:
    """A 运行编号／预算 ＋ 另一运行的真实执行器拼接：必须在启动前拒绝。"""
    harness_a, harness_b, b_result = _two_runs()
    binding = _binding_from(harness_a, executor=harness_b.executor)

    observed = _rejection_observations(binding, harness_a, harness_b, b_result)
    _assert_rejected(observed, "dual_path_binding_mismatch")


def test_closed_executor_rejected_before_runner() -> None:
    """已关闭的执行器：公开只读视图报告 closed，必须在启动前拒绝。"""
    harness_a, harness_b, b_result = _two_runs()
    asyncio.run(harness_a.executor.aclose())  # 真实关闭本地执行器
    binding = _binding_from(harness_a)

    observed = _rejection_observations(binding, harness_a, harness_b, b_result)
    _assert_rejected(observed, "run_binding_closed")


class _NoReader:
    """非法替身：没有公开只读绑定视图。"""


class _RaisingReader:
    def trusted_run_binding(self):  # type: ignore[no-untyped-def]
        raise RuntimeError("SENSITIVE-VIEW-MARKER")


class _NoneReader:
    def trusted_run_binding(self):  # type: ignore[no-untyped-def]
        return None


class _EmptyViewReader:
    """非法替身：视图存在但没有任何可核对字段。"""

    def trusted_run_binding(self):  # type: ignore[no-untyped-def]
        return object()


@pytest.mark.parametrize(
    ("reader", "code"),
    [
        (_NoReader(), "dual_path_binding_unverifiable"),
        (_RaisingReader(), "dual_path_binding_unverifiable"),
        (_NoneReader(), "dual_path_binding_unverifiable"),
        (_EmptyViewReader(), "dual_path_binding_mismatch"),
    ],
    ids=["missing", "raising", "none_view", "empty_view"],
)
def test_missing_or_invalid_binding_view_rejected(reader, code: str) -> None:
    """缺失／抛错／None／无字段的公开绑定视图一律固定拒绝。"""
    harness_a, harness_b, b_result = _two_runs()
    binding = _binding_from(harness_a, executor=reader)

    observed = _rejection_observations(binding, harness_a, harness_b, b_result)
    _assert_rejected(observed, code)


def test_matching_real_binding_registers_and_runs() -> None:
    """合法对照：同一真实预算与真实执行器正常登记并发布。"""
    from test_dual_path_simple_workflow import _run, _workflow

    harness = _simple_harness("合法绑定正文")
    binding = _simple_binding(harness)

    async def runner(request, recorder, vision_analysis):
        return await _run(_workflow(harness, mode="concise"))

    # ① 直接调用登记入口：返回绑定本请求的入口。
    direct = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    settler = direct.begin_dual_path_request(_request())
    assert settler.run_id == UUID(RUN_UUID)
    assert settler.has_release() is False

    # ② 独立执行器走完整流：正常发布。
    harness2 = _simple_harness("合法绑定正文")

    async def runner2(request, recorder, vision_analysis):
        return await _run(_workflow(harness2, mode="concise"))

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner2, binding=_simple_binding(harness2)))
    events = asyncio.run(_collect(RuntimeStreamService(executor), _request()))
    assert events[-1]["type"] == "completed"
    assert events[-1]["output"]["body"] == "合法绑定正文"
    assert harness2.budget.snapshot().closed_reason is None


def test_failed_precheck_does_not_consume_registration_slot() -> None:
    """失败预检不占住重复登记名额：修正为合法绑定后仍可首次登记。"""
    from services.runtime_executor import RuntimeWorkflowExecutionError

    harness_a, harness_b, _b_result = _two_runs()

    async def runner(request, recorder, vision_analysis):  # pragma: no cover
        raise AssertionError("本用例不运行")

    deps = _dependencies(runner=runner, binding=_binding_from(harness_a, budget=harness_b.budget))
    executor = RuntimeWorkflowExecutor(deps)

    with pytest.raises(RuntimeWorkflowExecutionError) as info:
        executor.begin_dual_path_request(_request())
    assert info.value.code == "dual_path_binding_mismatch"
    assert harness_a.budget.snapshot().closed_reason is None
    assert harness_b.budget.snapshot().closed_reason is None

    # 修正为合法绑定后，**首次**登记仍然成功。
    deps.dual_path = DualPathWorkflowDependencies(
        runner=runner,
        binding=_simple_binding(harness_a),
    )
    settler = executor.begin_dual_path_request(_request())
    assert settler.run_id == UUID(RUN_UUID)
    with pytest.raises(RuntimeWorkflowExecutionError) as again:
        executor.begin_dual_path_request(_request())
    assert again.value.code == "dual_path_settler_already_handed_off"


# ---------------------------------------------------------------------------
# 第九轮 · 二：预算关闭失败必须留下安全诊断，且不跳过撤销
# ---------------------------------------------------------------------------


def test_budget_close_failure_is_reported_and_still_revokes() -> None:
    """收口期原预算 close() 失败：原取消保持、留下固定诊断、资格仍撤销、收口有界。"""
    import services.dual_path_runtime_bridge as bridge_module
    from agent.dual_path import simple_workflow as simple_module
    from services.runtime_stream_service import terminal_settle_diagnostics
    from test_dual_path_simple_workflow import _run, _workflow

    other = _simple_harness("另一运行正文", run_id=UUID("c0ffee00-0000-4000-8000-0000000000c3"))
    other_result = asyncio.run(_run(_workflow(other, mode="concise")))
    assert simple_module.is_issued_release(other_result.binding) is True

    harness = _simple_harness("关闭失败正文")
    binding = _simple_binding(harness)

    def _failing_close() -> None:
        # **只让这一份原预算**的 close() 失败。
        raise RuntimeError("SENSITIVE-CLOSE-MARKER")

    harness.budget.close = _failing_close  # type: ignore[method-assign]

    captured: list[object] = []
    issued = asyncio.Event()
    release = asyncio.Event()
    swallowed: list[int] = []

    async def runner(request, recorder, vision_analysis):
        result = await _run(_workflow(harness, mode="concise"))
        captured.append(result)
        issued.set()
        while not release.is_set():
            try:
                await asyncio.wait_for(release.wait(), timeout=0.02)
            except asyncio.CancelledError:
                swallowed.append(1)
                continue
            except asyncio.TimeoutError:
                continue
        return result

    executor = RuntimeWorkflowExecutor(_dependencies(runner=runner, binding=binding))
    service = RuntimeStreamService(executor)

    before = bridge_module.settlement_diagnostics()
    settle_before = terminal_settle_diagnostics()

    async def drive():
        events: list[dict] = []

        async def consume():
            gen = service.stream(_request())
            try:
                async for line in gen:
                    events.append(json.loads(line))
            finally:
                await gen.aclose()

        task = asyncio.ensure_future(consume())
        for _ in range(40_000):
            if issued.is_set():
                break
            await asyncio.sleep(0)
        assert issued.is_set(), "运行器应已真实签发"

        task.cancel()
        try:
            await task
        except asyncio.CancelledError:
            pass
        task_cancelled = task.cancelled()

        release.set()
        for _ in range(40_000):
            if not service._owned_tasks:  # type: ignore[attr-defined]
                break
            await asyncio.sleep(0.005)
        return events, task_cancelled, len(service._owned_tasks)  # type: ignore[attr-defined]

    events, task_cancelled, owned = asyncio.run(drive())

    new_diagnostics = bridge_module.settlement_diagnostics()[len(before):]
    # ① 原取消保持。
    assert task_cancelled is True, "原取消必须保持"
    # ② 固定关闭失败诊断确实新增（标签唯一，不会被撤销失败的同名诊断掩盖）。
    assert "budget_close_failed" in new_diagnostics, new_diagnostics
    # ③ 真实资格仍撤销（关闭失败不得跳过撤销）。
    assert captured, "领域结果应已签发"
    assert simple_module.is_issued_release(captured[0].binding) is False
    # ④ 零 completed。
    assert [e for e in events if e["type"] == "completed"] == []
    # ⑤ 收口仍有界：迟到任务已退出。
    assert owned == 0
    # ⑥ 另一运行不受影响。
    assert simple_module.is_issued_release(other_result.binding) is True
    assert other.budget.snapshot().closed_reason is None
    # ⑦ 收口钩子没有把异常逃逸到流服务。
    assert terminal_settle_diagnostics() == settle_before
    # ⑧ 如实记录：预算**并未**被关闭——不以资格已撤销代替"预算已关闭"。
    assert harness.budget.snapshot().closed_reason is None, (
        "关闭失败不得被记为已关闭"
    )

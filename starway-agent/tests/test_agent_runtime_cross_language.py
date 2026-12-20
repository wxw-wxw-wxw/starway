"""任务 14：Python 侧同源跨语言黄金用例。

读取 Go 测试与 Python 共用的同源向量清单，用**正式** Python 契约模块校验
请求与事件；并驱动**真实** RuntimeStreamService 产出双路径主线事件流，逐条
用正式契约复核。两个方向各非零命中、零 Skip。
"""

from __future__ import annotations

import asyncio
import json
from pathlib import Path

import pytest  # noqa: F401 - 供未来参数化用例保留

from contracts.agent_runtime import (
    AgentRuntimeRequest,
    validate_agent_runtime_event_for_request,
)

VECTORS_PATH = (
    Path(__file__).resolve().parent.parent.parent
    / "starway-backend"
    / "internal"
    / "agentruntime"
    / "testdata"
    / "cross_language_vectors.json"
)


def _vectors() -> dict:
    return json.loads(VECTORS_PATH.read_text(encoding="utf-8"))


def test_vectors_file_is_shared_and_present() -> None:
    assert VECTORS_PATH.exists(), VECTORS_PATH
    vectors = _vectors()
    assert vectors["protocol_version"] == "1.5"
    assert vectors["requests"] and vectors["streams"]


def test_request_vectors_match_python_verdict() -> None:
    vectors = _vectors()
    checked = 0
    for vector in vectors["requests"]:
        try:
            request = AgentRuntimeRequest.model_validate(vector["payload"])
        except Exception:
            if vector["valid"]:
                raise AssertionError(f"合法请求被拒：{vector['name']}")
            continue
        assert vector["valid"], f"非法请求被接受：{vector['name']}"
        assert request.contract_version == "1.5"
        checked += 1
    assert checked > 0, "请求向量零命中"


def test_valid_stream_events_are_accepted_by_python_contract() -> None:
    vectors = _vectors()
    by_name = {v["name"]: v for v in vectors["requests"]}
    events = 0
    for stream in vectors["streams"]:
        if not stream["valid"]:
            continue
        request = AgentRuntimeRequest.model_validate(
            by_name[stream["request"]]["payload"]
        )
        for event in stream["events"]:
            payload = {"request_id": request.request_id, **event}
            validate_agent_runtime_event_for_request(payload, request)
            events += 1
    assert events > 0, "事件向量零命中"


def test_real_stream_service_output_is_valid_and_ordered() -> None:
    """真实 RuntimeStreamService 产出的事件流逐条通过正式契约校验。

    事件流来自**实际执行** SimpleWorkflow 的真实释放结果。
    """
    import pathlib
    import sys
    from uuid import UUID

    tests_dir = pathlib.Path(__file__).resolve().parent
    if str(tests_dir) not in sys.path:
        sys.path.insert(0, str(tests_dir))

    from services.dual_path_runtime_bridge import DualPathRunBinding
    from services.runtime_executor import (
        DualPathWorkflowDependencies,
        MainWorkflowDependencies,
        RuntimeWorkflowDependencies,
        RuntimeWorkflowExecutor,
        SideWorkflowDependencies,
    )
    from services.runtime_stream_service import RuntimeStreamService
    from test_dual_path_simple_workflow import (
        _candidate_payload,
        _harness,
        _json,
        _response,
        _run,
        _scripted,
        _workflow,
    )

    run_id = "11111111-1111-4111-8111-111111111111"
    payload = {
        "contract_version": "1.5",
        "request_id": "xlang-real-1",
        "run_id": run_id,
        "mode": "main",
        "execution_selection": "dual_path",
        "answer_mode": "concise",
        "user": {
            "id": "22222222-2222-4222-8222-222222222222",
            "role": "student",
        },
        "conversation": {
            "id": "33333333-3333-4333-8333-333333333333",
            "subject": "physics",
            "education_stage": "high",
        },
        "message": {
            "id": "44444444-4444-4444-8444-444444444444",
            "sequence_number": 1,
            "content": "1+1=?",
        },
        "context_policy": {
            "before_sequence": 1,
            "history_turn_limit": 10,
            "memory_enabled": False,
        },
        "anchor_message_id": None,
        "locale": "zh-CN",
        "deadline_at": "2099-09-10T12:00:00+08:00",
    }
    request = AgentRuntimeRequest.model_validate(payload)

    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="答案是 2。")))
        ),
        run_id=UUID(run_id),
    )

    async def runner(request, recorder, vision_analysis):
        recorder.record(
            role="simple_generator",
            stage="generating_candidate",
            status="succeeded",
        )
        return await _run(_workflow(harness, mode="concise"))

    binding = DualPathRunBinding(
        run_id=harness.run_id,
        answer_mode="concise",
        budget=harness.budget,
        executor=harness.executor,
    )

    dependencies = RuntimeWorkflowDependencies(
        context_repository=None,  # type: ignore[arg-type]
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
        dual_path=DualPathWorkflowDependencies(runner=runner, binding=binding),
    )
    service = RuntimeStreamService(RuntimeWorkflowExecutor(dependencies))

    async def collect() -> list[dict]:
        lines: list[dict] = []
        async for line in service.stream(request):
            lines.append(json.loads(line))
        return lines

    events = asyncio.run(collect())

    assert events, "真实流服务零事件"
    assert events[-1]["type"] == "completed"
    assert events[-1]["output"]["result_kind"] == "answer"
    assert events[-1]["output"]["body"] == "答案是 2。"

    # 每条事件都通过正式请求级校验。
    sequences: list[int] = []
    for event in events:
        validate_agent_runtime_event_for_request(event, request)
        if event["type"] == "step":
            sequences.append(event["step"]["sequence"])
    assert sequences == list(range(1, len(sequences) + 1))
    assert "delta" not in [event["type"] for event in events]


def _vector_items(events: list[dict]) -> list[object]:
    """把同源向量的事件序列还原成流服务输入项（不是逐帧校验，是完整序列回放）。"""
    from contracts.agent_runtime import (
        AgentRuntimeMainResultOutput,
        AgentRuntimeReviewEvaluationOutput,
        AgentRuntimeReviewGenerationOutput,
        AgentRuntimeStep,
        AgentRuntimeVisionAnalysis,
    )
    from services.runtime_stream_service import (
        RuntimeMainResult,
        RuntimeStep,
        RuntimeStructuredCompletion,
        VisionAnalysisResult,
    )

    items: list[object] = []
    for event in events:
        kind = event["type"]
        if kind in ("progress", "notice", "heartbeat", "error"):
            continue
        if kind == "delta":
            items.append(event["content"])
            continue
        if kind == "step":
            items.append(RuntimeStep(step=AgentRuntimeStep.model_validate(event["step"])))
            continue
        if kind == "vision_analysis":
            items.append(
                VisionAnalysisResult(
                    analysis=AgentRuntimeVisionAnalysis.model_validate(
                        event["analysis"]
                    ),
                    model_name=event["model_name"],
                    prompt_version=event["prompt_version"],
                    persistence_schema_version=event["persistence_schema_version"],
                    repaired=event["repaired"],
                )
            )
            continue
        if kind == "completed":
            output = event.get("output")
            if output is None:
                continue
            if "result_kind" in output:
                items.append(
                    RuntimeMainResult(
                        result=AgentRuntimeMainResultOutput.model_validate(output)
                    )
                )
            elif "question" in output:
                items.append(
                    RuntimeStructuredCompletion(
                        output=AgentRuntimeReviewGenerationOutput.model_validate(output)
                    )
                )
            else:
                items.append(
                    RuntimeStructuredCompletion(
                        output=AgentRuntimeReviewEvaluationOutput.model_validate(output)
                    )
                )
    return items


def test_shared_vectors_flow_through_python_sequence_judgment() -> None:
    """双向黄金（Python 方向）：合法与非法完整序列都经过正式序列判定。

    逐帧校验不算闭环——这里把每条向量回放进**真实** RuntimeStreamService，
    由其请求范围状态机判定接受/拒绝，并与向量的 valid 对账。
    """
    from services.runtime_stream_service import RuntimeStreamService

    vectors = _vectors()
    by_name = {v["name"]: v for v in vectors["requests"]}

    checked = 0
    for stream in vectors["streams"]:
        request = AgentRuntimeRequest.model_validate(by_name[stream["request"]]["payload"])
        items = _vector_items(stream["events"])

        def executor(_request, _items=items):
            async def produce():
                for item in _items:
                    yield item

            return produce()

        def begin_dual_path_request(request, _service=None):
            # 协议回放替身：直接产出向量事件，**没有任何真实运行副作用**，
            # 因此交出空操作入口（不关闭预算、不撤销签发）。仅用于序列判定。
            from services.runtime_stream_service import RuntimeRunTerminalSettler

            return RuntimeRunTerminalSettler(
                run_id=request.run_id,
                close_budget=lambda: None,
                revoke_release=lambda: None,
            )

        executor.begin_dual_path_request = begin_dual_path_request

        service = RuntimeStreamService(executor)

        async def drive(_service=service) -> list[dict]:
            events: list[dict] = []
            async for line in _service.stream(request):
                events.append(json.loads(line))
            return events

        events = asyncio.run(drive())
        accepted = events[-1]["type"] == "completed"
        assert accepted == stream["valid"], (
            stream["name"],
            stream["valid"],
            events[-1],
        )
        checked += 1

    assert checked > 0


def test_python_stream_service_rejects_illegal_complete_sequences() -> None:
    """Python 真实流服务也拒绝非法完整序列（不只把责任交给 Go）。

    用自定义执行器直接产出非法序列，经**正式** RuntimeStreamService 判定：
    必须受控失败且零成功终帧。逐帧结构校验不足以覆盖这些请求范围规则。
    """
    from services.runtime_executor import RuntimeWorkflowExecutor
    from services.runtime_stream_service import (
        RuntimeMainResult,
        RuntimeStep,
        RuntimeStreamService,
    )

    request = AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "xlang-illegal-1",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": "main",
            "execution_selection": "dual_path",
            "answer_mode": "concise",
            "user": {
                "id": "22222222-2222-4222-8222-222222222222",
                "role": "student",
            },
            "conversation": {
                "id": "33333333-3333-4333-8333-333333333333",
                "subject": "physics",
                "education_stage": "high",
            },
            "message": {
                "id": "44444444-4444-4444-8444-444444444444",
                "sequence_number": 1,
                "content": "1+1=?",
            },
            "context_policy": {
                "before_sequence": 1,
                "history_turn_limit": 10,
                "memory_enabled": False,
            },
            "anchor_message_id": None,
            "locale": "zh-CN",
            "deadline_at": "2099-09-10T12:00:00+08:00",
        }
    )

    from agent.dual_path.types import AnswerCandidate
    from contracts.agent_runtime import AgentRuntimeMainResultOutput, AgentRuntimeStep

    main_result = AgentRuntimeMainResultOutput.model_validate(
        {
            "run_id": str(request.run_id),
            "result_kind": "answer",
            "answer_mode": "concise",
            "execution_path": "agent",
            "upgraded_from_simple": False,
            "candidate_generation": 1,
            "candidate_id": "44444444-4444-4444-8444-444444444444",
            "check_strength": "semantic",
            "termination_reason": "answer_released",
            "body": "答案是 2。",
            "protocol_version": "1.5",
        }
    )

    def _step(sequence: int) -> RuntimeStep:
        return RuntimeStep(
            step=AgentRuntimeStep(
                sequence=sequence,
                role="solver",
                stage="generating_candidate",
                status="succeeded",
            )
        )

    cases = {
        "out_of_order_steps": [_step(2), _step(1), RuntimeMainResult(result=main_result)],
        "duplicate_release": [
            RuntimeMainResult(result=main_result),
            RuntimeMainResult(result=main_result),
        ],
        "step_after_terminal": [
            RuntimeMainResult(result=main_result),
            _step(1),
        ],
        "missing_release": [_step(1)],
    }

    async def run_case(items):
        def executor(_request):
            async def stream():
                for item in items:
                    yield item

            return stream()

        service = RuntimeStreamService(executor)
        events = []
        async for line in service.stream(request):
            events.append(json.loads(line))
        return events

    for name, items in cases.items():
        events = asyncio.run(run_case(items))
        assert any(e["type"] == "error" for e in events), (name, events)
        assert [e for e in events if e["type"] == "completed"] == [], (name, events)

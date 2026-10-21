"""任务 14 跨语言黄金探针（由 Go 测试以本卡解释器启动）。

两种模式，均只通过 stdin/stdout 交流 NDJSON，调试信息走 stderr：

- ``validate``：从 stdin 逐行读入 ``{"index","kind","payload","request"}``，
  用**正式** Python 契约模块校验，回写 ``{"index","valid","fact"}``。
- ``produce``：读取同源向量文件，用**正式**契约模型编码请求与事件；并对其中
  一条主线向量驱动**真实** RuntimeStreamService 产出 NDJSON，回写每个
  ``{"name","kind","json"}`` 或 ``{"name","kind","lines"}``。

本文件不是 pytest 用例（文件名不以 test_ 开头），不会被收集。
"""

from __future__ import annotations

import asyncio
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from contracts.agent_runtime import (  # noqa: E402
    AgentRuntimeEvent,
    AgentRuntimeRequest,
    validate_agent_runtime_event,
    validate_agent_runtime_event_for_request,
)


def _force_utf8_stdio() -> None:
    """stdin/stdout 统一为 UTF-8：协议帧按真实字节流动，不受本地代码页影响。"""
    for stream in (sys.stdin, sys.stdout):
        reconfigure = getattr(stream, "reconfigure", None)
        if reconfigure is not None:
            reconfigure(encoding="utf-8")


def _silence_stdout_logging() -> None:
    """探针的 stdout 是 NDJSON 协议通道：把库日志改到 stderr，避免污染协议帧。"""
    try:
        from loguru import logger as _logger

        _logger.remove()
        _logger.add(sys.stderr)
    except Exception:  # pragma: no cover - 无 loguru 时无需处理
        pass


def _emit(record: dict) -> None:
    sys.stdout.write(json.dumps(record, ensure_ascii=False) + "\n")
    sys.stdout.flush()


def _request_fact(request: AgentRuntimeRequest) -> dict:
    return {
        "request_id": request.request_id,
        "run_id": str(request.run_id),
        "mode": request.mode,
        "execution_selection": request.execution_selection,
        "answer_mode": request.answer_mode,
    }


def _event_fact(event: AgentRuntimeEvent) -> dict:
    fact = {"type": event.type, "request_id": event.request_id}
    if event.type == "step":
        fact["sequence"] = event.step.sequence
    if event.type == "completed" and event.output is not None:
        result = event.output
        if hasattr(result, "result_kind"):
            fact["result_kind"] = result.result_kind
            fact["body"] = result.body
            if result.execution_path:
                fact["execution_path"] = result.execution_path
    return fact


def validate_mode() -> int:
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        record = json.loads(line)
        index = record["index"]
        payload = json.loads(record["payload"])
        try:
            if record["kind"] == "request":
                request = AgentRuntimeRequest.model_validate(payload)
                fact = _request_fact(request)
            elif record["kind"] == "event":
                raw_request = record.get("request")
                if raw_request is not None:
                    request = AgentRuntimeRequest.model_validate(
                        json.loads(raw_request)
                    )
                    event = validate_agent_runtime_event_for_request(
                        payload, request
                    )
                else:
                    event = validate_agent_runtime_event(payload)
                fact = _event_fact(event)
            else:  # pragma: no cover - 协议外输入
                raise ValueError("unknown kind")
        except Exception as exc:
            # 只报异常类型名与字段定位（loc/type），不回显任何载荷正文。
            details = type(exc).__name__
            errors = getattr(exc, "errors", None)
            if callable(errors):
                try:
                    details = ";".join(
                        "{}:{}".format(
                            ".".join(str(part) for part in error.get("loc", ())),
                            error.get("type", ""),
                        )
                        for error in errors()[:3]
                    )
                except Exception:
                    details = type(exc).__name__
            _emit(
                {
                    "index": index,
                    "valid": False,
                    "fact": {},
                    "reason": details,
                }
            )
            continue
        _emit({"index": index, "valid": True, "fact": fact})
    return 0


def _load_vectors(path: str) -> dict:
    return json.loads(Path(path).read_text(encoding="utf-8"))


def _requests_by_name(vectors: dict) -> dict:
    return {
        vector["name"]: vector["payload"]
        for vector in vectors["requests"]
    }


def produce_mode(vectors_path: str) -> int:
    vectors = _load_vectors(vectors_path)
    by_name = _requests_by_name(vectors)

    for vector in vectors["requests"]:
        try:
            request = AgentRuntimeRequest.model_validate(vector["payload"])
        except Exception:
            # 非法向量：Python 侧编码面没有"非法请求的正式编码"，
            # 只报告它无法构建，交由 Go 侧按 own 判定对账。
            _emit({"name": vector["name"], "kind": "request", "json": None})
            continue
        _emit(
            {
                "name": vector["name"],
                "kind": "request",
                "json": request.model_dump_json(),
            }
        )

    for vector in vectors["streams"]:
        request_payload = by_name.get(vector["request"])
        if request_payload is None:
            _emit({"name": vector["name"], "kind": "stream", "lines": None})
            continue
        request = AgentRuntimeRequest.model_validate(request_payload)
        lines: list[str] | None = []
        for event in vector["events"]:
            payload = {
                "request_id": request.request_id,
                **event,
            }
            try:
                built = validate_agent_runtime_event_for_request(
                    payload, request
                )
            except Exception:
                lines = None
                break
            lines.append(built.model_dump_json())
        _emit({"name": vector["name"], "kind": "stream", "lines": lines})

    _emit_real_service_stream()

    return 0


def _emit_real_service_stream() -> None:
    """驱动真实 RuntimeStreamService 产出一条双路径主线事件流。

    事件流来自**实际执行** SimpleWorkflow 得到的真实释放结果，不是手工构造的
    领域对象；期望运行身份也用同一份真实预算与执行器。
    """
    from contracts.agent_runtime import AgentRuntimeRequest
    from services.dual_path_runtime_bridge import (
        DualPathRunBinding,
        StepRecorder,
    )
    from services.runtime_executor import (
        DualPathWorkflowDependencies,
        MainWorkflowDependencies,
        RuntimeWorkflowDependencies,
        RuntimeWorkflowExecutor,
        SideWorkflowDependencies,
    )
    from services.runtime_stream_service import RuntimeStreamService

    # 真实领域夹具：真实预算 / 执行器 / 调用层 + 假 SDK。
    from test_dual_path_simple_workflow import (
        _candidate_payload,
        _harness,
        _json,
        _response,
        _run,
        _scripted,
        _workflow,
    )
    from uuid import UUID

    _silence_stdout_logging()

    run_id = "11111111-1111-4111-8111-111111111111"
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="答案是 2。")))),
        run_id=UUID(run_id),
    )
    payload = {
        "contract_version": "1.5",
        "request_id": "xlang-real-service-1",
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

    async def runner(request, recorder: StepRecorder, vision_analysis):
        recorder.record(
            role="simple_generator",
            stage="generating_candidate",
            status="succeeded",
        )
        # 实际执行简化工作流：交出的是真实释放结果。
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

    async def collect() -> list[str]:
        lines: list[str] = []
        async for line in service.stream(request):
            lines.append(line.strip())
        return lines

    try:
        lines = asyncio.run(collect())
    except Exception as exc:  # pragma: no cover - 探针诊断
        sys.stderr.write(f"real service stream failed: {type(exc).__name__}\n")
        _emit({"name": "real_stream_service", "kind": "stream", "lines": None})
        return

    _emit({"name": "real_stream_service", "kind": "stream", "lines": lines})


def main() -> int:
    _force_utf8_stdio()

    if len(sys.argv) < 2:
        sys.stderr.write("usage: cross_language_probe.py <validate|produce> [vectors]\n")
        return 2
    mode = sys.argv[1]
    if mode == "validate":
        return validate_mode()
    if mode == "produce":
        return produce_mode(sys.argv[2])
    sys.stderr.write(f"unknown mode: {mode}\n")
    return 2


if __name__ == "__main__":
    raise SystemExit(main())

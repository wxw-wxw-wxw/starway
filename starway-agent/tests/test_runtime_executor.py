"""Runtime 工作流分派、复习路由和资源生命周期测试。"""

import asyncio
import json
from collections.abc import AsyncIterator
from datetime import UTC, datetime, timedelta
from typing import Any
from uuid import UUID

import pytest

from agent.review.clients import (
    ReviewModelTimeoutError,
)
from agent.review.schemas import ReviewEvaluationOutput, ReviewGenerationCheckOutput
from agent.vision_context import VISION_EVIDENCE_RULES
from contracts.agent_runtime import (
    AgentRuntimeRequest,
    AgentRuntimeVisionAnalysis,
)
from contracts.memory import MemorySearchResponse  # 构造检索服务的合法空响应。
from core.runtime_config import AgentRuntimeSettings
from services.review_context_repository import (
    ReviewContext,
    ReviewContextError,
    ReviewKnowledgePoint,
    ReviewPlanContext,
    ReviewSessionContext,
    ReviewTargetItem,
)
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeContext,
    RuntimeMessage,
    SideRuntimeContext,
    RuntimeSideTurn,
    RuntimeTurn,
)
from services.runtime_executor import (
    DualPathWorkflowDependencies,
    MainWorkflowDependencies,
    ReviewWorkflowDependencies,
    RuntimeWorkflowDependencies,
    RuntimeWorkflowExecutor,
    SideWorkflowDependencies,
    build_runtime_executor,
    build_runtime_workflow_dependencies,
    run_main_workflow,
)
from services.runtime_stream_service import (
    RuntimeStructuredCompletion,
    RuntimeWorkflowExecutionError,
)
from services.vision_analysis_service import (
    VisionAnalysisResult,
    VisionAnalysisService,
    VisionModelOutputError,
    VisionModelTimeoutError,
    VisionModelUnavailableError,
    VisionOutputInvalidError,
    VisionRequestNotEligibleError,
)
from services.vision_image_loader import (
    LoadedVisionImage,
    VisionImageDownloadTimeoutError,
    VisionImageDownloadUnavailableError,
    VisionImageIntegrityError,
    VisionImageSourceNotAllowedError,
)


REVIEW_SESSION_ID = UUID(
    "90000000-0000-4000-8000-000000000001"
)

REVIEW_ITEM_ID = UUID(
    "a0000000-0000-4000-8000-000000000001"
)

REVIEW_PLAN_ID = UUID(
    "80000000-0000-4000-8000-000000000001"
)

REVIEW_KNOWLEDGE_POINT_ID = UUID(
    "b0000000-0000-4000-8000-000000000001"
)

REVIEW_CONVERSATION_ID = UUID(
    "33333333-3333-4333-8333-333333333333"
)

PUBLIC_QUESTION = "解方程 3x - 4 = 11，并写出检验步骤。"

PRIVATE_STANDARD_ANSWER = (
    "移项得 3x = 15，x = 5；检验 3×5-4=11 成立。"
)

PUBLIC_FEEDBACK = "移项和结论都正确，检验步骤写得很完整。"

PRIVATE_REASON = "关键步骤与隐藏参考答案逐条一致。"


def review_runtime_request(
    mode: str = "review_generate",
) -> AgentRuntimeRequest:
    """构造一个经过契约校验的复习 Runtime 请求。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": f"executor-{mode}",
            "run_id": (
                "11111111-1111-4111-8111-111111111111"
            ),
            "mode": mode,
            "user": {
                "id": (
                    "22222222-2222-4222-8222-222222222222"
                ),
                "role": "student",
            },
            "conversation": {
                "id": str(REVIEW_CONVERSATION_ID),
                "subject": "math",
                "education_stage": "high",
            },
            "anchor_message_id": None,
            "review_session_id": str(REVIEW_SESSION_ID),
            "review_item_id": str(REVIEW_ITEM_ID),
            "locale": "zh-CN",
            "deadline_at": (
                datetime.now(UTC) + timedelta(minutes=5)
            ).isoformat(),
        }
    )


def review_context(
    *,
    status: str = "pending_generation",
    difficulty: str = "medium",
) -> ReviewContext:
    """构造一份最小可用的只读复习上下文。"""
    return ReviewContext(
        system_rules=("只处理当前知识点。",),
        knowledge_point=ReviewKnowledgePoint(
            id=REVIEW_KNOWLEDGE_POINT_ID,
            canonical_key=(
                "math.high.equation.linear_equation_one_variable"
            ),
            display_name="一元一次方程",
            subject="math",
            education_stage="high",
            origin="catalog",
            status="canonical",
        ),
        plan=ReviewPlanContext(
            id=REVIEW_PLAN_ID,
            stage=2,
            status="active",
            next_review_at=datetime(
                2026, 9, 16, tzinfo=UTC
            ),
            last_reviewed_at=None,
        ),
        session=ReviewSessionContext(
            id=REVIEW_SESSION_ID,
            status="generating",
            start_stage=2,
            # 数据库里的题数是"已经正式出过的题数"：第 2 题出题时前面只出过 1 题。
            item_count=1,
            conversation_id=REVIEW_CONVERSATION_ID,
            plan_id=REVIEW_PLAN_ID,
        ),
        target_item=ReviewTargetItem(
            id=REVIEW_ITEM_ID,
            ordinal=2,
            difficulty=difficulty,
            status=status,
            question_content=(
                PUBLIC_QUESTION
                if status != "pending_generation"
                else None
            ),
            standard_answer=(
                PRIVATE_STANDARD_ANSWER
                if status != "pending_generation"
                else None
            ),
            grading_rules=(
                {
                    "version": 1,
                    "items": [
                        {
                            "criterion": "移项正确",
                            "points": 2,
                        },
                    ],
                }
                if status != "pending_generation"
                else None
            ),
            student_answer=(
                "移项得 3x = 15，两边同除以 3，x = 5。"
                if status != "pending_generation"
                else None
            ),
        ),
        profile=None,
        learning_events=(),
        source_excerpts=(),
        completed_items=(),
    )


def structured_model_payload(
    mode: str,
) -> dict[str, object]:
    """按复习模式构造合法的假模型结构。"""
    if mode == "review_generate":
        return {
            "question_content": PUBLIC_QUESTION,
            "question_type": "calculation",
            "difficulty": "medium",
            "standard_answer": PRIVATE_STANDARD_ANSWER,
            "grading_rules": {
                "version": 1,
                "items": [
                    {"criterion": "移项正确", "points": 2},
                ],
            },
            "knowledge_points": ["一元一次方程"],
        }

    return {
        "result": "passed",
        "confidence": 0.9,
        "feedback": PUBLIC_FEEDBACK,
        "reason": PRIVATE_REASON,
    }


class FakeReviewContextRepository:
    """记录请求并返回固定复习上下文或固定错误。"""

    def __init__(
        self,
        *,
        context: ReviewContext | None = None,
        error: Exception | None = None,
    ) -> None:
        self.context = context or review_context()
        self.error = error
        self.requests: list[AgentRuntimeRequest] = []

    async def load(
        self,
        request: AgentRuntimeRequest,
    ) -> ReviewContext:
        self.requests.append(request)

        if self.error is not None:
            raise self.error

        return self.context


class FakeStructuredModel:
    """记录结构化调用的假复习模型。"""

    def __init__(
        self,
        *,
        payload: dict[str, object] | None = None,
        check_payload: dict[str, object] | None = None,
        error: Exception | None = None,
        block: bool = False,
    ) -> None:
        self.calls: list[dict[str, object]] = []
        self._payload = payload
        self._check_payload = check_payload
        self._error = error
        self._block = block
        self.started = asyncio.Event()
        self.cancelled = asyncio.Event()

    async def complete_structured(
        self,
        *,
        schema,
        messages,
        model,
        max_output_tokens,
        timeout_seconds,
    ):
        self.calls.append(
            {
                "schema": schema,
                "messages": messages,
                "model": model,
                "max_output_tokens": max_output_tokens,
                "timeout_seconds": timeout_seconds,
            }
        )
        self.started.set()

        if self._block:
            try:
                await asyncio.Event().wait()
            except asyncio.CancelledError:
                self.cancelled.set()
                raise

        if self._error is not None:
            raise self._error

        if schema is ReviewGenerationCheckOutput:
            return schema.model_validate(self._check_payload or {
                "rubric_coverage": "评分规则覆盖解法", "verdict": "pass", "issues": [],
            })

        return schema.model_validate(
            self._payload
            if self._payload is not None
            else structured_model_payload("review_generate")
        )


def review_dependencies(
    *,
    model: FakeStructuredModel,
    generation_model: str = "review-generation-model",
    evaluation_model: str = "review-evaluation-model",
    generation_timeout_seconds: float = 120.0,
    evaluation_timeout_seconds: float = 120.0,
) -> ReviewWorkflowDependencies:
    """构造复习工作流依赖。"""
    return ReviewWorkflowDependencies(
        model_client=model,  # type: ignore[arg-type]
        generation_model=generation_model,
        evaluation_model=evaluation_model,
        generation_timeout_seconds=generation_timeout_seconds,
        evaluation_timeout_seconds=(
            evaluation_timeout_seconds
        ),
    )


def review_ready_dependencies(
    repository: FakeReviewContextRepository,
    *,
    model: FakeStructuredModel,
    main_repository: "FakeContextRepository | None" = None,
    review: ReviewWorkflowDependencies | None = None,
    review_context_repository: (
        FakeReviewContextRepository | None
    ) = None,
) -> RuntimeWorkflowDependencies:
    """在普通依赖上补上复习路由所需的显式依赖。"""
    dependencies = empty_dependencies(
        main_repository or FakeContextRepository()
    )
    dependencies.review = (
        review
        if review is not None
        else review_dependencies(model=model)
    )
    dependencies.review_context_repository = (
        review_context_repository
        if review_context_repository is not None
        else repository  # type: ignore[assignment]
    )
    return dependencies


# 图片描述符与结构化分析的固定测试值。
# 地址与摘要只用于满足协议校验：假主机、占位摘要、固定签名值。
VISION_IMAGE_IDS = (
    "99999999-9999-4999-8999-999999999999",
    "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
    "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
)

VISION_SHA256 = "0123456789abcdef" * 4

VISION_FETCH_URL = "https://objects.test/vision/one.png?sig=fixed"

VISION_FAR_FUTURE = "2099-01-01T00:00:00+08:00"


def vision_image_payload(
    ordinal: int = 1,
) -> dict[str, Any]:
    """构造一张与 ordinal 一致的合法图片描述符。"""
    return {
        "id": VISION_IMAGE_IDS[ordinal - 1],
        "ordinal": ordinal,
        "mime_type": "image/png",
        "size_bytes": 123456,
        "width": 1600,
        "height": 900,
        "sha256": VISION_SHA256,
        "fetch_url": VISION_FETCH_URL,
        "expires_at": VISION_FAR_FUTURE,
    }


def vision_analysis_payload(
    status: str = "sufficient",
    ordinal: int = 1,
) -> dict[str, Any]:
    """
    构造三种状态各自的最小合法结构化视觉分析。

    三状态的必填与禁止字段由协议层冻结，这里按同一张状态矩阵构造。
    """
    payload: dict[str, Any] = {
        "schema_version": "1",
        "status": status,
        "images": [
            {
                "id": VISION_IMAGE_IDS[ordinal - 1],
                "ordinal": ordinal,
                "transcribed_text": "题干与图形转写文本",
                "observations": [
                    {
                        "text": "题干写明 AB 垂直于 CD",
                        "evidence_source": "explicit_text",
                        "confidence": 0.9,
                    }
                ],
                "quality_issues": [],
            }
        ],
        "cross_image_notes": [],
        "uncertainties": [],
    }

    if status == "sufficient":
        payload["combined_problem_text"] = "求角 x 的度数。"

    elif status == "needs_clarification":
        payload["combined_problem_text"] = "求角 x 的度数。"
        payload["clarification_question"] = (
            "请确认图中角 x 的位置。"
        )
        payload["uncertainties"] = [
            {
                "description": "角标可能模糊",
                "image_ids": [VISION_IMAGE_IDS[ordinal - 1]],
            }
        ]

    else:
        payload["reupload_reason"] = (
            "图片过于模糊，无法可靠识别题目。"
        )
        payload["uncertainties"] = [
            {
                "description": "题干区域模糊",
                "image_ids": [VISION_IMAGE_IDS[ordinal - 1]],
            }
        ]
        payload["images"] = [
            {
                "id": VISION_IMAGE_IDS[ordinal - 1],
                "ordinal": ordinal,
                "transcribed_text": "",
                "observations": [],
                "quality_issues": [],
            }
        ]

    return payload


def vision_analysis(
    status: str = "sufficient",
    ordinal: int = 1,
) -> AgentRuntimeVisionAnalysis:
    """构造一份经过协议校验的结构化视觉分析。"""
    return AgentRuntimeVisionAnalysis.model_validate(
        vision_analysis_payload(status, ordinal)
    )


def vision_result(
    status: str = "sufficient",
    ordinal: int = 1,
) -> VisionAnalysisResult:
    """
    构造一份完整的读图结果。

    四个来源字段都填成可辨识的固定值，
    用来证明执行器完整传递而没有丢弃或伪造它们。
    """
    return VisionAnalysisResult(
        analysis=vision_analysis(status, ordinal),
        model_name="vision-test-model",
        prompt_version="vision-prompt-v1",
        persistence_schema_version="2026-09-vision-1",
        repaired=True,
    )


def runtime_request(
    mode: str = "main",
    *,
    images: int = 0,
    reusable: dict[str, Any] | None = None,
    clarification: dict[str, Any] | None = None,
    question: str = "解释这个公式。",
) -> AgentRuntimeRequest:
    """
    构造一个经过契约校验的 Runtime 请求。

    reusable 只用于带图主线的复用候选：协议层会拒绝其他模式携带它。

    clarification 只用于回答澄清、继续主线的带图请求：协议层要求它
    必须携带图片，且新消息正文与上下文里的回答逐字一致。
    """
    payload = {
        "contract_version": "1.5",
        "request_id": f"executor-{mode}",
        "run_id": "11111111-1111-4111-8111-111111111111",
        "mode": mode,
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
            "id": (
                "44444444-4444-4444-8444-444444444444"
            ),
            "sequence_number": 2,
            "content": question,
        },
        "context_policy": {
            "before_sequence": 2,
            "history_turn_limit": 3 if mode == "side" else 10,
            "memory_enabled": False,
        },
        "anchor_message_id": (
            "55555555-5555-4555-8555-555555555555"
            if mode == "side"
            else None
        ),
        "side_thread_id": (
            "66666666-6666-4666-8666-666666666666"
            if mode == "side"
            else None
        ),
        "locale": "zh-CN",
        "deadline_at": (
            datetime.now(UTC) + timedelta(minutes=5)
        ).isoformat(),
    }

    if images:
        payload["images"] = [
            vision_image_payload(ordinal)
            for ordinal in range(1, images + 1)
        ]

    if reusable is not None:
        payload["reusable_vision_analysis"] = reusable

    if clarification is not None:
        payload["clarification_context"] = clarification

    return AgentRuntimeRequest.model_validate(payload)


def main_context() -> MainRuntimeContext:
    """构造一轮主线只读上下文。"""
    created_at = datetime.now(UTC)
    return MainRuntimeContext(
        history=(
            RuntimeTurn(
                user_message=RuntimeMessage(
                    id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
                    sequence_number=1,
                    role="user",
                    content="先问一个基础问题。",
                    status="completed",
                    created_at=created_at,
                ),
                assistant_message=RuntimeMessage(
                    id=UUID("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
                    sequence_number=1,
                    role="assistant",
                    content="这是基础回答。",
                    status="completed",
                    created_at=created_at,
                ),
            ),
        )
    )


def side_context() -> SideRuntimeContext:
    """构造一轮旁路只读上下文。"""
    created_at = datetime.now(UTC)
    return SideRuntimeContext(
        anchor_message=RuntimeMessage(
            id=UUID("55555555-5555-4555-8555-555555555555"),
            sequence_number=1,
            role="assistant",
            content="主回答锚点。",
            status="completed",
            created_at=created_at,
        ),
        main_history=main_context().history,
        summary_content=None,
        side_history=(
            RuntimeSideTurn(
                turn_number=1,
                question_content="旁路上一个问题。",
                answer_content="旁路上一个回答。",
            ),
        ),
    )


class FakeContextRepository:
    """按请求模式返回上下文的假仓储。"""

    def __init__(self) -> None:
        self.requests: list[AgentRuntimeRequest] = []

    async def load(self, request: AgentRuntimeRequest) -> RuntimeContext:
        self.requests.append(request)
        if request.mode == "main":
            return RuntimeContext(main=main_context())
        return RuntimeContext(side=side_context())


class FakeCloseable:
    """记录关闭调用的假外部资源。"""

    def __init__(self, name: str, calls: list[str]) -> None:
        self.name = name
        self.calls = calls

    async def close(self) -> None:
        self.calls.append(self.name)


def empty_dependencies(
    repository: FakeContextRepository,
    *,
    vision_service: Any = None,
    memory_search_service: Any = None,
) -> RuntimeWorkflowDependencies:
    """构造只用于路由测试的显式依赖。"""
    sentinel = object()
    return build_runtime_workflow_dependencies(
        context_repository=repository,  # type: ignore[arg-type]
        vision_analysis_service=vision_service,
        memory_search_service=memory_search_service,
        main=MainWorkflowDependencies(
            model="main-model",
            temperature=0.2,
            vector_store=sentinel,
            llm_client=sentinel,  # type: ignore[arg-type]
            question_planner=sentinel,
            math_task_extractor=sentinel,
            physics_modeler=sentinel,
            solution_draft_generator=sentinel,
            calculation_step_verifier=sentinel,
            solution_verification_agent=sentinel,
            solution_revision_agent=sentinel,
        ),
        side=SideWorkflowDependencies(
            model="side-model",
            temperature=0.4,
            llm_client=sentinel,  # type: ignore[arg-type]
        ),
    )


@pytest.mark.asyncio
async def test_executor_selects_main_workflow_and_loads_context():
    """main 请求必须进入核心图，且只读上下文先被加载。"""
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)
    calls: list[str] = []

    async def main_runner(**kwargs) -> AsyncIterator[str]:
        calls.append(kwargs["context"].history[0].user_message.content)
        yield "main-answer"

    async def side_runner(**kwargs) -> AsyncIterator[str]:
        calls.append("side")
        yield "side-answer"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
        side_runner=side_runner,
    )

    output = [
        item
        async for item in executor(runtime_request("main"))
    ]

    assert output == ["main-answer"]
    assert calls == ["先问一个基础问题。"]
    assert len(repository.requests) == 1


@pytest.mark.asyncio
async def test_executor_generation_diagnostic_distinguishes_early_close(monkeypatch):
    import json

    class Sink:
        def __init__(self):
            self.messages = []

        def info(self, message):
            self.messages.append(message)

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)

    async def main_runner(**kwargs):
        kwargs["diagnostics"].outlet_selected("legacy_free_text", ("draft_unavailable",))
        yield "first chunk"
        await asyncio.Event().wait()

    monkeypatch.setattr("services.runtime_executor.run_main_workflow", main_runner)
    executor = RuntimeWorkflowExecutor(dependencies)
    stream = executor(runtime_request("main"))
    assert await anext(stream) == "first chunk"
    await stream.aclose()

    events = [json.loads(line) for line in sink.messages]
    assert events[-1]["event"] == "generation_end"
    assert events[-1]["status"] == "closed"


@pytest.mark.asyncio
async def test_dual_path_failure_is_recorded_after_real_step_registration_and_reraised(monkeypatch):
    from agent.dual_path.model_client import ModelClientError

    class Sink:
        def __init__(self):
            self.messages = []
        def info(self, message):
            self.messages.append(message)

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)
    failure = ModelClientError(
        "SYNTHETIC_PRIVATE_EXCEPTION_SENTINEL",
        code="model_output_invalid",
        records=(),
    )

    async def runner(request, recorder, _vision):
        recorder.record(role="classifier", stage="classifying", status="started")
        recorder.record(role="classifier", stage="classifying", status="succeeded")
        recorder.record(role="solver", stage="calculating", status="succeeded", action="call_tool")
        raise failure

    dependencies.dual_path = DualPathWorkflowDependencies(runner=runner)
    request = runtime_request("main").model_copy(update={"execution_selection": "dual_path"})
    assert request.execution_selection == "dual_path"
    executor = RuntimeWorkflowExecutor(dependencies)
    stream = executor(request)

    async def consume():
        return [item async for item in stream]

    with pytest.raises(ModelClientError) as raised:
        await asyncio.wait_for(consume(), timeout=3)

    assert raised.value is failure
    events = [json.loads(line) for line in sink.messages]
    assert [item["event"] for item in events] == [
        "dual_path_stage", "dual_path_stage", "dual_path_stage", "dual_path_failure"
    ]
    failure_event = events[-1]
    assert failure_event["failure_code"] == "model_output_invalid"
    assert failure_event["last_observed_role"] == "solver"
    assert failure_event["last_observed_stage"] == "calculating"
    assert failure_event["last_model_role"] == "classifier"
    assert failure_event["last_model_stage"] == "classifying"
    assert failure_event["last_model_status"] == "succeeded"
    assert failure_event["records_scope"] == "failed_operation"
    assert failure_event["attempt_records_available"] is True
    assert failure_event["attempt_records_count"] == 0
    assert "SYNTHETIC_PRIVATE_EXCEPTION_SENTINEL" not in "".join(sink.messages)


@pytest.mark.asyncio
async def test_real_model_client_failure_attempt_roundtrips_executor_writer_container_host(monkeypatch, tmp_path):
    import contextlib
    import importlib.util
    import io
    import logging
    import sys
    from pathlib import Path

    from agent.dual_path.model_client import ModelClientError
    test_module_path = Path(__file__).with_name("test_dual_path_model_client.py")
    helper_spec = importlib.util.spec_from_file_location("dual_path_model_client_test_helpers", test_module_path)
    assert helper_spec is not None and helper_spec.loader is not None
    helper_module = importlib.util.module_from_spec(helper_spec)
    sys.modules[helper_spec.name] = helper_module
    helper_spec.loader.exec_module(helper_module)

    from services.answer_diagnostics import _SafeRotatingFileHandler
    log_path = tmp_path / "answer_diagnostic.jsonl"
    logger = logging.Logger("diagnostic-executor-roundtrip")
    handler = _SafeRotatingFileHandler(log_path, maxBytes=1024 * 1024, backupCount=1, encoding="utf-8")
    handler.setFormatter(logging.Formatter("%(message)s"))
    logger.addHandler(handler)
    monkeypatch.setattr("services.answer_diagnostics._LOG", logger)
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)
    async def refusal_handler(*_args, **_kwargs):
        return helper_module._response(content=None, refusal="synthetic refusal")

    harness = helper_module._Harness(
        budget=helper_module._budget(),
        handlers={"classifier": refusal_handler},
    )

    async def runner(request, recorder, _vision):
        recorder.record(role="classifier", stage="classifying", status="started")
        try:
            await harness.client.complete_structured(
                role="classifier", context=helper_module._context("classifier"),
                validator=json.loads, purpose="work",
            )
        except ModelClientError:
            recorder.record(role="classifier", stage="classifying", status="failed")
            raise
        raise AssertionError("refusal response must fail classification")

    dependencies.dual_path = DualPathWorkflowDependencies(runner=runner)
    stream = RuntimeWorkflowExecutor(dependencies)(
        runtime_request("main").model_copy(update={"execution_selection": "dual_path"})
    )
    with pytest.raises(ModelClientError) as raised:
        _ = [item async for item in stream]

    assert len(harness.requests("classifier")) == 1
    attempt = raised.value.records[0]
    assert attempt.finish_label == "refusal"
    assert attempt.charge is not None and attempt.charge.charged_tokens > 0
    handler.flush()
    events = [json.loads(line) for line in log_path.read_text(encoding="utf-8").splitlines()]
    failure = events[-1]
    assert failure["event"] == "dual_path_failure"
    assert failure["attempt_records_count"] == 1
    assert failure["attempts"][0]["finish_label"] == "refusal"
    assert failure["attempts"][0]["charged_tokens"] == attempt.charge.charged_tokens
    assert failure["last_model_role"] == "classifier"
    assert failure["last_model_status"] == "failed"

    logger.removeHandler(handler)
    handler.close()
    log_path.chmod(0o666)

    root = Path(__file__).resolve().parents[2]
    spec = importlib.util.spec_from_file_location("inspect_run_executor_roundtrip", root / "deploy" / "inspect_run.py")
    assert spec is not None and spec.loader is not None
    inspect_run = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(inspect_run)
    source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f"Path({str(tmp_path)!r})")
    output = io.StringIO()
    previous = sys.argv
    try:
        sys.argv = ["container-reader", "--request-id", failure["request_id"]]
        with contextlib.redirect_stdout(output):
            exec(compile(source, "container-reader", "exec"), {})
    finally:
        sys.argv = previous
    container = json.loads(output.getvalue())
    host = inspect_run._safe_result(container, request_id=failure["request_id"])
    assert container["matches"] == 3
    assert host["matches"] == 3
    failure_record = host["records"][-1]
    assert failure_record["event"] == "dual_path_failure"
    assert failure_record["attempts"][0]["finish_label"] == "refusal"
    assert failure_record["last_model_role"] == "classifier"


@pytest.mark.asyncio
async def test_swallowed_dependency_cancellation_is_not_recorded_as_finished(monkeypatch):
    import json

    class Sink:
        def __init__(self):
            self.messages = []
        def info(self, message):
            self.messages.append(message)

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    entered = asyncio.Event()
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)

    async def runner(**kwargs):
        kwargs["diagnostics"].outlet_selected("legacy_free_text", ("draft_unavailable",))
        entered.set()
        try:
            await asyncio.Event().wait()
        except asyncio.CancelledError:
            pass
        yield "late synthetic result"

    monkeypatch.setattr("services.runtime_executor.run_main_workflow", runner)
    executor = RuntimeWorkflowExecutor(dependencies)
    async def consume():
        return [item async for item in executor(runtime_request("main"))]
    task = asyncio.create_task(consume())
    await asyncio.wait_for(entered.wait(), timeout=2)
    task.cancel()
    assert await asyncio.wait_for(task, timeout=2) == ["late synthetic result"]  # business return semantics unchanged
    events = [json.loads(line) for line in sink.messages]
    assert events[-1]["event"] == "generation_end"
    assert events[-1]["status"] == "cancelled"


@pytest.mark.asyncio
async def test_executor_selects_side_workflow_without_main_runner():
    """side 请求只能进入简化图，不调用主核心图。"""
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)
    calls: list[str] = []

    async def main_runner(**kwargs) -> AsyncIterator[str]:
        calls.append("main")
        yield "unexpected"

    async def side_runner(**kwargs) -> AsyncIterator[str]:
        context = kwargs["context"]
        calls.append(
            f"{context.anchor_message.content}:{len(context.side_history)}"
        )
        yield "side-answer"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
        side_runner=side_runner,
    )

    output = [
        item
        async for item in executor(runtime_request("side"))
    ]

    assert output == ["side-answer"]
    assert calls == ["主回答锚点。:1"]


@pytest.mark.asyncio
async def test_main_executor_passes_force_memory_policy_into_fixed_workflow(
    monkeypatch,
):
    """main 执行器把运行模式送进规划后执行的固定检索节点。"""
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)

    class FakeMemorySearchService:
        def __init__(self) -> None:
            self.requests = []

        async def search(self, request):
            self.requests.append(request)
            return MemorySearchResponse(candidates=())

    memory_search_service = FakeMemorySearchService()
    captured_modes: list[str] = []

    async def fake_core_stream(**kwargs) -> AsyncIterator[str]:
        state = await kwargs["context_loader"](kwargs["state"])
        state = await kwargs["memory_retrieval_loader"](state)
        captured_modes.append(kwargs["state"].request_id)
        yield "main-answer"

    monkeypatch.setattr(
        "services.runtime_executor.run_agent_core_stream",
        fake_core_stream,
    )
    request = runtime_request("main").model_copy(
        update={"memory_search_mode": "force"}
    )
    output = [
        content
        async for content in run_main_workflow(
            request=request,
            context=main_context(),
            dependencies=dependencies.main,
            memory_search_service=memory_search_service,
        )
    ]

    assert output == ["main-answer"]
    assert captured_modes == [request.request_id]
    assert len(memory_search_service.requests) == 1


@pytest.mark.asyncio
async def test_runtime_dependencies_close_resources_once_in_reverse_order():
    """生命周期关闭应逆序且幂等，避免重复释放客户端。"""
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)
    calls: list[str] = []
    dependencies.closeables = (
        FakeCloseable("database", calls),
        FakeCloseable("model", calls),
    )

    await dependencies.close()
    await dependencies.close()

    assert calls == ["model", "database"]


@pytest.mark.asyncio
async def test_runtime_dependencies_close_continues_and_retries_only_failed_resource():
    """单项关闭失败不得跳过余项；重试只触碰失败资源且不虚报完成。"""

    class CloseProbe:
        def __init__(self, name: str, calls: list[str], *, fail_once: bool = False):
            self.name = name
            self.calls = calls
            self.fail_once = fail_once

        async def close(self):
            self.calls.append(self.name)
            if self.fail_once:
                self.fail_once = False
                raise RuntimeError("do not expose")

    calls: list[str] = []
    dependencies = empty_dependencies(FakeContextRepository())
    dependencies.closeables = (
        CloseProbe("db", calls),
        CloseProbe("redis", calls, fail_once=True),
        CloseProbe("model", calls),
    )

    first = await dependencies.close()
    assert first.complete is False
    assert first.attempted == 3
    assert first.closed == 2
    assert first.failed_categories == ("resource_2",)
    assert calls == ["model", "redis", "db"]

    second = await dependencies.close()
    assert second.complete is True
    assert second.attempted == 1
    assert second.closed == 1
    assert second.failed_categories == ()
    assert calls == ["model", "redis", "db", "redis"]


@pytest.mark.asyncio
async def test_executor_routes_review_generate_without_main_context():
    """出题请求只加载复习上下文，公开题面按 delta 输出。"""
    repository = FakeReviewContextRepository()
    main_repository = FakeContextRepository()
    model = FakeStructuredModel(
        payload=structured_model_payload(
            "review_generate"
        )
    )
    dependencies = review_ready_dependencies(
        repository,
        model=model,
        main_repository=main_repository,
    )
    executor = RuntimeWorkflowExecutor(dependencies)

    output = [
        item
        async for item in executor(
            review_runtime_request("review_generate")
        )
    ]

    assert main_repository.requests == []
    assert repository.requests[0].mode == "review_generate"

    prompt = model.calls[0]
    assert prompt["model"] == "review-generation-model"
    assert prompt["timeout_seconds"] == 120.0
    assert prompt["schema"].__name__ == (
        "ReviewGenerationOutput"
    )

    assert output[0] == PUBLIC_QUESTION
    assert isinstance(
        output[1], RuntimeStructuredCompletion
    )
    assert output[1].output.question == PUBLIC_QUESTION
    assert (
        output[1].output.standard_answer
        == PRIVATE_STANDARD_ANSWER
    )
    # 隐藏参考答案只出现在完成载荷里，不进入公开文本。
    assert PRIVATE_STANDARD_ANSWER not in "".join(
        item for item in output if isinstance(item, str)
    )
    assert len(output) == 2


@pytest.mark.asyncio
async def test_executor_blocks_review_question_after_second_rejection():
    model = FakeStructuredModel(check_payload={
        "rubric_coverage": "遗漏了一条等价解法",
        "verdict": "revise",
        "issues": [{"kind": "rubric_mismatch", "detail": "校验内部详情"}],
    })
    executor = RuntimeWorkflowExecutor(review_ready_dependencies(FakeReviewContextRepository(), model=model))

    with pytest.raises(RuntimeWorkflowExecutionError) as raised:
        async for _ in executor(review_runtime_request("review_generate")):
            pytest.fail("未通过校验的题目不能输出任何片段或完成载荷")

    assert raised.value.code == "review_output_invalid"
    assert "校验内部详情" not in str(raised.value)
    assert len(model.calls) == 4


@pytest.mark.asyncio
async def test_executor_routes_review_evaluate_with_public_feedback():
    """评价请求带出公开反馈和内部理由，理由不进入 delta。"""
    repository = FakeReviewContextRepository(
        context=review_context(
            status="pending_evaluation"
        )
    )
    model = FakeStructuredModel(
        payload=structured_model_payload(
            "review_evaluate"
        )
    )
    dependencies = review_ready_dependencies(
        repository,
        model=model,
    )
    executor = RuntimeWorkflowExecutor(dependencies)

    output = [
        item
        async for item in executor(
            review_runtime_request("review_evaluate")
        )
    ]

    assert model.calls[0]["model"] == (
        "review-evaluation-model"
    )
    assert model.calls[0]["schema"] is (
        ReviewEvaluationOutput
    )
    assert output[0] == PUBLIC_FEEDBACK
    assert output[1].output.feedback == PUBLIC_FEEDBACK
    assert output[1].output.reason == PRIVATE_REASON
    assert PRIVATE_REASON not in "".join(
        item for item in output if isinstance(item, str)
    )


@pytest.mark.asyncio
async def test_executor_maps_review_model_error_to_safe_runtime_error():
    """模型超时按稳定代码和安全文案交给传输层。"""
    repository = FakeReviewContextRepository()
    model = FakeStructuredModel(
        error=ReviewModelTimeoutError()
    )
    executor = RuntimeWorkflowExecutor(
        review_ready_dependencies(
            repository,
            model=model,
        )
    )

    with pytest.raises(
        RuntimeWorkflowExecutionError
    ) as raised:
        async for _ in executor(
            review_runtime_request("review_generate")
        ):
            raise AssertionError("失败运行不能输出内容")

    assert raised.value.code == "review_timeout"
    assert raised.value.retryable is True
    assert "复习模型响应超时" in raised.value.safe_message


@pytest.mark.asyncio
async def test_executor_maps_review_context_error_to_safe_runtime_error():
    """复习上下文不可用时返回固定安全文案，不泄露内部原因。"""
    repository = FakeReviewContextRepository(
        error=ReviewContextError(
            "review session does not belong to the user"
        )
    )
    model = FakeStructuredModel()
    executor = RuntimeWorkflowExecutor(
        review_ready_dependencies(
            repository,
            model=model,
        )
    )

    with pytest.raises(
        RuntimeWorkflowExecutionError
    ) as raised:
        async for _ in executor(
            review_runtime_request("review_generate")
        ):
            raise AssertionError("失败运行不能输出内容")

    assert (
        raised.value.code == "review_context_unavailable"
    )
    assert raised.value.safe_message == (
        "复习内容暂时不可用，请稍后重试"
    )
    assert "does not belong" not in (
        raised.value.safe_message
    )
    assert model.calls == []


@pytest.mark.asyncio
async def test_executor_reports_unavailable_review_dependencies():
    """复习依赖缺失时按依赖不可用降级，不调用模型。"""
    repository = FakeReviewContextRepository()
    model = FakeStructuredModel()
    dependencies = empty_dependencies(
        FakeContextRepository()
    )
    executor = RuntimeWorkflowExecutor(dependencies)

    with pytest.raises(
        RuntimeWorkflowExecutionError
    ) as raised:
        async for _ in executor(
            review_runtime_request("review_evaluate")
        ):
            raise AssertionError("失败运行不能输出内容")

    assert (
        raised.value.code == "runtime_dependency_unavailable"
    )
    assert raised.value.safe_message == (
        "复习功能暂时不可用，请稍后重试"
    )
    assert repository.requests == []
    assert model.calls == []


@pytest.mark.asyncio
async def test_executor_rejects_review_state_before_calling_model():
    """题目状态不允许出题时在调用模型前失败。"""
    repository = FakeReviewContextRepository(
        context=review_context(
            status="awaiting_answer"
        )
    )
    model = FakeStructuredModel()
    executor = RuntimeWorkflowExecutor(
        review_ready_dependencies(
            repository,
            model=model,
        )
    )

    with pytest.raises(
        RuntimeWorkflowExecutionError
    ) as raised:
        async for _ in executor(
            review_runtime_request("review_generate")
        ):
            raise AssertionError("失败运行不能输出内容")

    assert raised.value.code == "review_state_invalid"
    assert raised.value.retryable is True
    assert model.calls == []


@pytest.mark.asyncio
async def test_executor_propagates_cancellation_into_review_model_call():
    """取消复习运行必须传播进模型调用，不留下悬挂请求。"""
    repository = FakeReviewContextRepository()
    model = FakeStructuredModel(block=True)
    executor = RuntimeWorkflowExecutor(
        review_ready_dependencies(
            repository,
            model=model,
        )
    )

    async def consume() -> None:
        async for _ in executor(
            review_runtime_request("review_generate")
        ):
            raise AssertionError("阻塞运行不能输出内容")

    task = asyncio.create_task(consume())
    await asyncio.wait_for(model.started.wait(), timeout=1)

    task.cancel()

    with pytest.raises(asyncio.CancelledError):
        await task

    assert len(model.calls) == 1
    assert model.cancelled.is_set()


@pytest.mark.asyncio
async def test_executor_review_routing_keeps_main_and_side_on_legacy_path():
    """带复习依赖的执行器仍然按旧路径处理 main 和 side。"""
    repository = FakeContextRepository()
    model = FakeStructuredModel()
    dependencies = review_ready_dependencies(
        FakeReviewContextRepository(),
        model=model,
        main_repository=repository,
    )
    calls: list[str] = []

    async def main_runner(**kwargs) -> AsyncIterator[str]:
        calls.append("main")
        yield "main-answer"

    async def side_runner(**kwargs) -> AsyncIterator[str]:
        calls.append("side")
        yield "side-answer"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
        side_runner=side_runner,
    )

    main_output = [
        item
        async for item in executor(runtime_request("main"))
    ]
    side_output = [
        item
        async for item in executor(runtime_request("side"))
    ]

    assert main_output == ["main-answer"]
    assert side_output == ["side-answer"]
    assert calls == ["main", "side"]
    assert model.calls == []


# --- 图片三状态视觉闸门 -----------------------------------------------------


class FakeVisionAnalysisService:
    """记录调用并按下发脚本返回结果或抛出异常的假读图服务。"""

    def __init__(
        self,
        *,
        result: VisionAnalysisResult | None = None,
        error: BaseException | None = None,
        events: list[str] | None = None,
    ) -> None:
        self.calls: list[AgentRuntimeRequest] = []
        self._result = result
        self._error = error
        self._events = events

    async def analyze(
        self,
        request: AgentRuntimeRequest,
    ) -> VisionAnalysisResult:
        self.calls.append(request)

        if self._events is not None:
            self._events.append("analyze")

        if self._error is not None:
            raise self._error

        assert self._result is not None

        return self._result


class CountingMemorySearchService:
    """只统计调用次数的假记忆检索服务。"""

    def __init__(self) -> None:
        self.requests: list[Any] = []

    async def search(self, request: Any) -> MemorySearchResponse:
        self.requests.append(request)
        return MemorySearchResponse(candidates=())


class RecordingContextRepository(FakeContextRepository):
    """把上下文加载时机写进共享事件表，用于断言与读图的先后顺序。"""

    def __init__(self, events: list[str]) -> None:
        super().__init__()
        self._events = events

    async def load(self, request: AgentRuntimeRequest) -> RuntimeContext:
        self._events.append("load")
        return await super().load(request)


async def main_runner_never_called(
    **kwargs: Any,
) -> AsyncIterator[str]:
    """下游零调用的反向证明：一旦被调用就立刻失败。"""
    raise AssertionError("非充分状态不得进入主线工作流")
    yield  # pragma: no cover


@pytest.mark.asyncio
async def test_executor_text_main_never_calls_vision_service():
    """纯文字 main：视觉零调用，先加载上下文，再进入 main runner。"""
    repository = FakeContextRepository()
    service = FakeVisionAnalysisService(result=vision_result())
    dependencies = empty_dependencies(
        repository,
        vision_service=service,
    )
    seen: list[bool] = []

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        # 纯文字路径完全不传 vision_analysis 关键字，
        # 保持任务 9 之前的原参数集合。
        seen.append("vision_analysis" in kwargs)
        yield "main-answer"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
    )

    output = [
        item
        async for item in executor(runtime_request("main"))
    ]

    assert output == ["main-answer"]
    assert service.calls == []
    assert seen == [False]
    assert len(repository.requests) == 1


@pytest.mark.asyncio
async def test_executor_text_main_runs_without_vision_dependency():
    """纯文字请求不读取也不检查视觉依赖。"""
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        yield "main-answer"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
    )

    output = [
        item
        async for item in executor(runtime_request("main"))
    ]

    assert output == ["main-answer"]
    assert len(repository.requests) == 1


@pytest.mark.asyncio
async def test_executor_text_main_keeps_legacy_main_runner_signature():
    """
    纯文字请求按任务 9 之前的原参数集合调用 main runner。

    这里刻意使用严格关键字签名、显式不接受 vision_analysis 的
    旧式注入 runner：只要纯文字路径多传一个关键字，就会在调用点
    直接抛 TypeError，本用例因此能真正顶出接口不兼容。
    """
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)
    received: list[dict[str, Any]] = []

    async def legacy_main_runner(
        *,
        request: Any,
        context: Any,
        dependencies: Any,
        memory_search_service: Any,
    ) -> AsyncIterator[str]:
        received.append(
            {
                "request": request,
                "context": context,
                "dependencies": dependencies,
                "memory_search_service": memory_search_service,
            }
        )

        yield "legacy-answer"

    request = runtime_request("main")

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=legacy_main_runner,
    )

    output = [
        item async for item in executor(request)
    ]

    assert output == ["legacy-answer"]
    assert len(received) == 1
    assert received[0]["request"] is request
    assert received[0]["dependencies"] is dependencies.main
    assert (
        received[0]["context"].history[0].user_message.content
        == "先问一个基础问题。"
    )
    assert received[0]["memory_search_service"] is None
    assert len(repository.requests) == 1


@pytest.mark.asyncio
async def test_executor_image_main_analyzes_once_before_loading_context():
    """图片 sufficient：读图恰好一次，且先于上下文加载与主线工作流。"""
    events: list[str] = []
    repository = RecordingContextRepository(events)
    result = vision_result("sufficient")
    service = FakeVisionAnalysisService(
        result=result,
        events=events,
    )
    dependencies = empty_dependencies(
        repository,
        vision_service=service,
    )
    seen: list[Any] = []

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        events.append("main_runner")
        seen.append(kwargs["vision_analysis"])
        yield "main-answer"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
    )

    output = [
        item
        async for item in executor(runtime_request("main", images=1))
    ]

    assert len(service.calls) == 1
    assert len(output) == 2

    # 执行器内部输出完整读图结果，四个来源字段一个不少。
    assert isinstance(output[0], VisionAnalysisResult)
    assert output[0].analysis.status == "sufficient"
    assert output[0].model_name == "vision-test-model"
    assert output[0].prompt_version == "vision-prompt-v1"
    assert output[0].persistence_schema_version == (
        "2026-09-vision-1"
    )
    assert output[0].repaired is True

    # 主线只拿到结构化分析本身，不需要也不接收来源元数据。
    assert seen == [result.analysis]
    assert output[1] == "main-answer"
    assert events == ["analyze", "load", "main_runner"]
    assert len(repository.requests) == 1


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "status",
    ["needs_clarification", "needs_reupload"],
)
async def test_executor_non_sufficient_reads_nothing_downstream(
    status: str,
):
    """非充分状态连上下文都不读，下游与记忆全部零调用。"""
    events: list[str] = []
    repository = RecordingContextRepository(events)
    memory_service = CountingMemorySearchService()
    service = FakeVisionAnalysisService(
        result=vision_result(status),
        events=events,
    )
    dependencies = empty_dependencies(
        repository,
        vision_service=service,
        memory_search_service=memory_service,
    )

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner_never_called,
    )

    output = [
        item
        async for item in executor(runtime_request("main", images=1))
    ]

    assert len(service.calls) == 1
    assert len(output) == 1
    assert isinstance(output[0], VisionAnalysisResult)
    assert output[0].analysis.status == status

    assert repository.requests == []
    assert events == ["analyze"]
    assert memory_service.requests == []


@pytest.mark.asyncio
async def test_executor_image_main_requires_vision_dependency():
    """带图片请求缺少视觉依赖时返回固定可重试错误，且不读上下文。"""
    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository)

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner_never_called,
    )

    with pytest.raises(RuntimeWorkflowExecutionError) as raised:
        [
            item
            async for item in executor(
                runtime_request("main", images=1)
            )
        ]

    assert raised.value.code == "vision_dependency_unavailable"
    assert raised.value.safe_message == (
        "图片分析服务暂时不可用，请稍后重试"
    )
    assert raised.value.retryable is True
    assert repository.requests == []


# 九行冻结映射表：每类视觉错误对应唯一 code、安全消息与可重试标记。
VISION_ERROR_CASES = [
    (
        VisionRequestNotEligibleError(),
        "vision_request_invalid",
        "图片请求不符合处理要求，请重新提交",
        False,
    ),
    (
        VisionImageSourceNotAllowedError(),
        "vision_image_unavailable",
        "图片暂时无法读取，请重试",
        True,
    ),
    (
        VisionImageDownloadTimeoutError(),
        "vision_image_timeout",
        "图片读取超时，请重试",
        True,
    ),
    (
        VisionImageDownloadUnavailableError(),
        "vision_image_unavailable",
        "图片暂时无法读取，请重试",
        True,
    ),
    (
        VisionImageIntegrityError(),
        "vision_image_unavailable",
        "图片内容校验失败，请重试",
        True,
    ),
    (
        VisionModelTimeoutError(),
        "vision_model_timeout",
        "图片分析超时，请重试",
        True,
    ),
    (
        VisionModelUnavailableError(),
        "vision_model_unavailable",
        "图片分析服务暂时不可用，请稍后重试",
        True,
    ),
    (
        VisionModelOutputError(),
        "vision_output_invalid",
        "图片分析结果无效，请重试",
        True,
    ),
    (
        VisionOutputInvalidError(),
        "vision_output_invalid",
        "图片分析结果无效，请重试",
        True,
    ),
]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("error", "code", "message", "retryable"),
    VISION_ERROR_CASES,
    ids=[
        type(error).__name__
        for error, _code, _message, _retryable in VISION_ERROR_CASES
    ],
)
async def test_executor_maps_vision_errors_to_frozen_codes(
    error: BaseException,
    code: str,
    message: str,
    retryable: bool,
):
    """每类视觉技术错误都映射到冻结的 code、消息与可重试标记。"""
    repository = FakeContextRepository()
    service = FakeVisionAnalysisService(error=error)
    dependencies = empty_dependencies(
        repository,
        vision_service=service,
    )

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner_never_called,
    )

    with pytest.raises(RuntimeWorkflowExecutionError) as raised:
        [
            item
            async for item in executor(
                runtime_request("main", images=1)
            )
        ]

    assert raised.value.code == code
    assert raised.value.safe_message == message
    assert raised.value.retryable is retryable
    assert len(service.calls) == 1
    assert repository.requests == []


@pytest.mark.asyncio
async def test_executor_maps_unknown_vision_exception_to_safe_fallback():
    """未预期异常使用安全兜底，公开文本不含原始异常内容。"""
    sentinel = "https://objects.test/vision/one.png?sig=SENTINEL-URL"
    repository = FakeContextRepository()
    service = FakeVisionAnalysisService(error=RuntimeError(sentinel))
    dependencies = empty_dependencies(
        repository,
        vision_service=service,
    )

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner_never_called,
    )

    with pytest.raises(RuntimeWorkflowExecutionError) as raised:
        [
            item
            async for item in executor(
                runtime_request("main", images=1)
            )
        ]

    assert raised.value.code == "vision_analysis_failed"
    assert raised.value.safe_message == "图片分析失败，请稍后重试"
    assert raised.value.retryable is True
    assert sentinel not in str(raised.value)
    assert sentinel not in repr(raised.value)

    # 原始异常只允许留在服务端异常链里。
    assert isinstance(raised.value.__cause__, RuntimeError)
    assert repository.requests == []


@pytest.mark.asyncio
async def test_executor_propagates_vision_cancellation():
    """取消必须原样传播，不得降级成普通错误事件。"""
    repository = FakeContextRepository()
    service = FakeVisionAnalysisService(
        error=asyncio.CancelledError()
    )
    dependencies = empty_dependencies(
        repository,
        vision_service=service,
    )

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner_never_called,
    )

    with pytest.raises(asyncio.CancelledError):
        [
            item
            async for item in executor(
                runtime_request("main", images=1)
            )
        ]

    assert len(service.calls) == 1
    assert repository.requests == []


@pytest.mark.asyncio
async def test_executor_side_and_review_never_touch_vision_service():
    """side 与两种复习模式的调用顺序不变，视觉服务零调用。"""
    repository = FakeContextRepository()
    service = FakeVisionAnalysisService(result=vision_result())
    calls: list[str] = []

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        calls.append("main")
        yield "main-answer"

    async def side_runner(**kwargs: Any) -> AsyncIterator[str]:
        calls.append("side")
        yield "side-answer"

    side_executor = RuntimeWorkflowExecutor(
        empty_dependencies(
            repository,
            vision_service=service,
        ),
        main_runner=main_runner,
        side_runner=side_runner,
    )

    side_output = [
        item
        async for item in side_executor(runtime_request("side"))
    ]

    # 出题用默认上下文；评价必须处于待评价状态并带专属结构。
    generate_dependencies = review_ready_dependencies(
        FakeReviewContextRepository(),
        model=FakeStructuredModel(),
    )
    generate_dependencies.vision_analysis_service = service  # type: ignore[assignment]

    evaluate_dependencies = review_ready_dependencies(
        FakeReviewContextRepository(
            context=review_context(status="pending_evaluation")
        ),
        model=FakeStructuredModel(
            payload=structured_model_payload("review_evaluate")
        ),
    )
    evaluate_dependencies.vision_analysis_service = service  # type: ignore[assignment]

    generate_output = [
        item
        async for item in RuntimeWorkflowExecutor(
            generate_dependencies
        )(review_runtime_request("review_generate"))
    ]
    evaluate_output = [
        item
        async for item in RuntimeWorkflowExecutor(
            evaluate_dependencies
        )(review_runtime_request("review_evaluate"))
    ]

    assert side_output == ["side-answer"]
    assert len(generate_output) == 2
    assert evaluate_output[0] == PUBLIC_FEEDBACK
    assert len(evaluate_output) == 2
    assert calls == ["side"]
    assert service.calls == []


@pytest.mark.asyncio
async def test_run_main_workflow_injects_vision_context_once(
    monkeypatch,
):
    """sufficient 分析经适配器进入 AgentState，且只注入一次。"""
    captured: list[Any] = []

    async def fake_core_stream(**kwargs: Any):
        captured.append(kwargs["state"])
        yield "answer"

    monkeypatch.setattr(
        "services.runtime_executor.run_agent_core_stream",
        fake_core_stream,
    )

    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository).main
    request = runtime_request("main", images=1)
    analysis = vision_analysis("sufficient")

    output = [
        item
        async for item in run_main_workflow(
            request=request,
            context=main_context(),
            dependencies=dependencies,
            vision_analysis=analysis,
        )
    ]

    assert output == ["answer"]
    state = captured[0]
    compact = analysis.model_dump_json(exclude_none=True)

    assert state.runtime_vision_context == compact
    assert state.question.count("系统生成的结构化图片分析：") == 1
    assert state.question.count(compact) == 1
    assert state.question.startswith(
        f"用户原始问题：\n{request.message.content}\n\n"
    )
    assert state.question.endswith(VISION_EVIDENCE_RULES)

    # 来源字段与敏感值都不得进入问题上下文。
    assert "vision-test-model" not in state.question
    assert "vision-prompt-v1" not in state.question
    assert "2026-09-vision-1" not in state.question
    assert VISION_FETCH_URL not in state.question
    assert VISION_SHA256 not in state.question
    assert "base64" not in state.question


@pytest.mark.asyncio
async def test_run_main_workflow_keeps_plain_question_without_vision(
    monkeypatch,
):
    """无视觉参数时问题逐字符等于原问题，视觉字段保持 None。"""
    captured: list[Any] = []

    async def fake_core_stream(**kwargs: Any):
        captured.append(kwargs["state"])
        yield "answer"

    monkeypatch.setattr(
        "services.runtime_executor.run_agent_core_stream",
        fake_core_stream,
    )

    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository).main
    request = runtime_request("main")

    output = [
        item
        async for item in run_main_workflow(
            request=request,
            context=main_context(),
            dependencies=dependencies,
        )
    ]

    assert output == ["answer"]
    state = captured[0]
    assert state.question == request.message.content
    assert state.runtime_vision_context is None


# --- 任务 11：兼容复用端到端（真实读图服务 + 假下载器 / 假模型） ------------


VISION_REUSE_SECRET = "executor-reuse-test-placeholder-secret-001"


def reuse_settings() -> AgentRuntimeSettings:
    """三个版本字段与 reusable_candidate() 默认值逐字一致。"""
    return AgentRuntimeSettings(
        shared_secret=VISION_REUSE_SECRET,
        vision_model="vision-test-model",
        vision_prompt_version="vision-prompt-v1",
        vision_schema_version="2026-09-vision-1",
    )


def reusable_candidate(
    status: str = "sufficient",
    *,
    ordinal: int = 1,
    **overrides: Any,
) -> dict[str, Any]:
    """构造与 reuse_settings() 三个版本字段一致的复用候选。"""
    payload: dict[str, Any] = {
        "analysis": vision_analysis_payload(status, ordinal),
        "model_name": "vision-test-model",
        "prompt_version": "vision-prompt-v1",
        "persistence_schema_version": "2026-09-vision-1",
        "repaired": True,
    }
    payload.update(overrides)

    return payload


class TripwireVisionLoader:
    """被调用即失败的下载器：复用路径必须零下载。"""

    def __init__(self) -> None:
        self.call_count = 0

    async def load(self, images: Any) -> tuple[LoadedVisionImage, ...]:
        self.call_count += 1
        raise AssertionError("复用路径不得下载图片")


class TripwireVisionClient:
    """被调用即失败的视觉客户端：复用路径必须零模型调用。"""

    def __init__(self) -> None:
        self.call_count = 0

    async def complete_vision(self, **kwargs: Any) -> str:
        self.call_count += 1
        raise AssertionError("复用路径不得调用视觉模型")


class ScriptedVisionLoader:
    """返回固定图片字节的下载替身，用于不兼容路径。"""

    CONTENT = b"\x89PNG\r\n\x1a\nreuse-fallback-payload"

    def __init__(self) -> None:
        self.call_count = 0

    async def load(self, images: Any) -> tuple[LoadedVisionImage, ...]:
        self.call_count += 1

        return tuple(
            LoadedVisionImage(
                id=image.id,
                ordinal=image.ordinal,
                mime_type=image.mime_type,
                width=image.width,
                height=image.height,
                content=self.CONTENT,
            )
            for image in images
        )


class ScriptedVisionClient:
    """只返回固定结构化分析的视觉客户端替身。"""

    def __init__(self, analysis: dict[str, Any]) -> None:
        self.call_count = 0
        self._analysis = analysis

    async def complete_vision(self, **kwargs: Any) -> str:
        self.call_count += 1
        return json.dumps(self._analysis, ensure_ascii=False)


def real_vision_service(
    loader: Any,
    client: Any,
) -> VisionAnalysisService:
    """装配真实的读图服务，验证复用发生在服务内部而非测试替身里。"""
    return VisionAnalysisService(
        settings=reuse_settings(),
        loader=loader,
        client=client,
    )


@pytest.mark.asyncio
async def test_executor_reuses_compatible_candidate_without_reading_images():
    """
    兼容候选直接复用：下载器与视觉模型零调用，随后进入现有主线工作流。

    下载器与客户端都是绊线替身，任何一次真实调用都会立刻失败。
    """
    events: list[str] = []
    repository = RecordingContextRepository(events)
    dependencies = empty_dependencies(
        repository,
        vision_service=real_vision_service(
            TripwireVisionLoader(),
            TripwireVisionClient(),
        ),
    )

    seen: list[Any] = []

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        seen.append(kwargs["vision_analysis"])
        yield "角 x 是 60 度。"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
    )

    output = [
        item
        async for item in executor(
            runtime_request(
                "main",
                images=1,
                reusable=reusable_candidate(),
            )
        )
    ]

    assert len(output) == 2
    assert isinstance(output[0], VisionAnalysisResult)
    assert output[0].repaired is True
    assert output[0].analysis.status == "sufficient"
    assert output[1] == "角 x 是 60 度。"

    # 复用结果与请求里的候选是同一份分析，且上下文只加载一次。
    assert seen == [output[0].analysis]
    assert events == ["load"]


@pytest.mark.asyncio
async def test_executor_reused_non_sufficient_candidate_reads_nothing_downstream():
    """
    复用来的非充分结果同样在读上下文与进入工作流之前结束。

    非充分不是失败：运行正常完成，只是没有回答文本。
    """
    events: list[str] = []
    repository = RecordingContextRepository(events)
    dependencies = empty_dependencies(
        repository,
        vision_service=real_vision_service(
            TripwireVisionLoader(),
            TripwireVisionClient(),
        ),
    )

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner_never_called,
    )

    output = [
        item
        async for item in executor(
            runtime_request(
                "main",
                images=1,
                reusable=reusable_candidate("needs_reupload"),
            )
        )
    ]

    assert len(output) == 1
    assert isinstance(output[0], VisionAnalysisResult)
    assert output[0].analysis.status == "needs_reupload"
    assert output[0].repaired is True

    # 下游零调用：没有加载上下文，也没有进入主线工作流。
    assert events == []
    assert repository.requests == []


@pytest.mark.asyncio
async def test_executor_incompatible_candidate_reads_images_again():
    """
    版本不兼容时忽略候选、正常读图：下载与模型各一次。

    不兼容不是用户错误：这里必须正常产出首次成功（repaired=False）
    的结果，而不是抛错或复用不兼容的旧分析。
    """
    loader = ScriptedVisionLoader()
    client = ScriptedVisionClient(
        vision_analysis_payload("sufficient")
    )

    events: list[str] = []
    repository = RecordingContextRepository(events)
    dependencies = empty_dependencies(
        repository,
        vision_service=real_vision_service(loader, client),
    )

    seen: list[Any] = []

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        seen.append(kwargs["vision_analysis"])
        yield "角 x 是 60 度。"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
    )

    output = [
        item
        async for item in executor(
            runtime_request(
                "main",
                images=1,
                reusable=reusable_candidate(
                    prompt_version="vision-prompt-v0"
                ),
            )
        )
    ]

    assert loader.call_count == 1
    assert client.call_count == 1

    assert isinstance(output[0], VisionAnalysisResult)
    assert output[0].repaired is False
    assert output[0].analysis.status == "sufficient"
    assert events == ["load"]


@pytest.mark.asyncio
async def test_executor_text_main_never_consults_reusable_candidate():
    """
    纯文字路径不读取候选、不变更既有调用参数。

    请求里根本不会出现候选字段，而且真实读图服务一次也不被调用：
    下载器与模型都是绊线替身。
    """
    events: list[str] = []
    repository = RecordingContextRepository(events)
    loader = TripwireVisionLoader()
    client = TripwireVisionClient()
    dependencies = empty_dependencies(
        repository,
        vision_service=real_vision_service(loader, client),
    )

    seen: list[Any] = []

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        seen.append(sorted(kwargs))
        yield "动量守恒。"

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
    )

    request = runtime_request("main")

    assert request.reusable_vision_analysis is None

    output = [
        item
        async for item in executor(request)
    ]

    assert output == ["动量守恒。"]
    assert loader.call_count == 0
    assert client.call_count == 0
    assert events == ["load"]
    assert seen == [[
        "context",
        "dependencies",
        "memory_search_service",
        "request",
    ]]


# --- 任务 12：澄清继续的运行路径 ---------------------------------------------


CLARIFICATION_ID = "66666666-6666-4666-8666-666666666666"

CLARIFICATION_SOURCE_MESSAGE_ID = (
    "77777777-7777-4777-8777-777777777777"
)

CLARIFICATION_SOURCE_RUN_ID = (
    "88888888-8888-4888-8888-888888888888"
)

CLARIFICATION_SOURCE_QUESTION = "如图，AB 垂直于 CD，求角 x 的度数。"

CLARIFICATION_ANSWER = "题干最后一行写的是求角 ABC 的度数。"


def clarification_context_payload(
    ordinal: int = 1,
) -> dict[str, Any]:
    """
    构造与同一张图片匹配的澄清上下文。

    来源分析就是那次运行留下的 needs_clarification 结果：协议层
    要求它与请求里的图片逐张对应。
    """
    source = vision_analysis_payload(
        "needs_clarification", ordinal
    )

    return {
        "id": CLARIFICATION_ID,
        "source_message_id": CLARIFICATION_SOURCE_MESSAGE_ID,
        "source_run_id": CLARIFICATION_SOURCE_RUN_ID,
        "source_question_content": CLARIFICATION_SOURCE_QUESTION,
        "clarification_question": source[
            "clarification_question"
        ],
        "answer_content": CLARIFICATION_ANSWER,
        "source_vision_analysis": {
            "analysis": source,
            "model_name": "vision-test-model",
            "prompt_version": "vision-prompt-v1",
            "persistence_schema_version": "2026-09-vision-1",
            "repaired": True,
        },
    }


def clarification_request() -> AgentRuntimeRequest:
    """回答澄清、继续主线：一句回答 + 原图 + 来源上下文。"""
    return runtime_request(
        "main",
        images=1,
        clarification=clarification_context_payload(),
        question=CLARIFICATION_ANSWER,
    )


@pytest.mark.asyncio
async def test_executor_clarification_sufficient_continues_into_main_workflow(
    monkeypatch,
):
    """
    澄清继续的充分结果照常进入主线：读图一次 → 读上下文 → 核心图。

    规划与解题看到的问题文本由原问题、本次回答与本次结构化分析
    三段拼成，不再是那句脱离题干的学生回答。
    """
    captured: list[Any] = []

    async def fake_core_stream(**kwargs: Any):
        captured.append(kwargs["state"])
        yield "角 x 是 60 度。"

    monkeypatch.setattr(
        "services.runtime_executor.run_agent_core_stream",
        fake_core_stream,
    )

    events: list[str] = []
    repository = RecordingContextRepository(events)
    service = FakeVisionAnalysisService(
        result=vision_result("sufficient"),
        events=events,
    )
    dependencies = empty_dependencies(
        repository,
        vision_service=service,
    )

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        events.append("main_runner")
        async for item in run_main_workflow(**kwargs):
            yield item

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
    )

    request = clarification_request()

    output = [
        item async for item in executor(request)
    ]

    assert len(output) == 2
    assert isinstance(output[0], VisionAnalysisResult)
    assert output[0].analysis.status == "sufficient"
    assert output[1] == "角 x 是 60 度。"

    # 顺序：先读图，再读上下文，最后进核心图。
    assert len(service.calls) == 1
    assert events == ["analyze", "load", "main_runner"]
    assert len(repository.requests) == 1

    state = captured[0]
    compact = output[0].analysis.model_dump_json(
        exclude_none=True
    )

    assert state.question.startswith(
        f"用户原始问题：\n{CLARIFICATION_SOURCE_QUESTION}\n\n"
        f"用户补充的澄清回答：\n{CLARIFICATION_ANSWER}\n\n"
        "系统生成的结构化图片分析：\n"
    )
    assert state.question.endswith(VISION_EVIDENCE_RULES)
    assert state.question.count(CLARIFICATION_ANSWER) == 1
    assert state.question.count(compact) == 1
    assert state.runtime_vision_context == compact

    # 历史与记忆照常装配：澄清继续不是一次孤立提问。
    assert len(state.history) == 2


@pytest.mark.asyncio
async def test_executor_clarification_question_excludes_source_analysis(
    monkeypatch,
):
    """
    来源分析只用于读图提示词，不得进入主线的问题文本。

    它描述的是"上一次看不懂什么"，把它塞进解题上下文会让模型
    以为那些疑点仍然成立。
    """
    captured: list[Any] = []

    async def fake_core_stream(**kwargs: Any):
        captured.append(kwargs["state"])
        yield "角 x 是 60 度。"

    monkeypatch.setattr(
        "services.runtime_executor.run_agent_core_stream",
        fake_core_stream,
    )

    repository = FakeContextRepository()
    dependencies = empty_dependencies(
        repository,
        vision_service=FakeVisionAnalysisService(
            result=vision_result("sufficient"),
        ),
    )

    async def main_runner(**kwargs: Any) -> AsyncIterator[str]:
        async for item in run_main_workflow(**kwargs):
            yield item

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner,
    )

    output = [
        item async for item in executor(clarification_request())
    ]

    assert output[-1] == "角 x 是 60 度。"

    state = captured[0]

    # 来源分析的疑点与追问都不在问题文本里。
    assert "角标可能模糊" not in state.question
    assert "请确认图中角 x 的位置。" not in state.question
    assert "needs_clarification" not in state.question

    # 来源字段同样不进入。
    for forbidden in (
        "vision-test-model",
        "vision-prompt-v1",
        "2026-09-vision-1",
        "repaired",
        "model_name",
        "persistence_schema_version",
        VISION_FETCH_URL,
        VISION_SHA256,
    ):
        assert forbidden not in state.question
        assert forbidden not in state.runtime_vision_context


@pytest.mark.asyncio
async def test_executor_clarification_reupload_reads_nothing_downstream():
    """
    澄清继续读图后仍是重传结论：与初次读图同一口径，下游零调用。

    不加载数据库上下文、不检索记忆、不进入任何解题工作流；
    运行正常完成，只是没有回答文本。
    """
    events: list[str] = []
    repository = RecordingContextRepository(events)
    memory_service = CountingMemorySearchService()
    service = FakeVisionAnalysisService(
        result=vision_result("needs_reupload"),
        events=events,
    )
    dependencies = empty_dependencies(
        repository,
        vision_service=service,
        memory_search_service=memory_service,
    )

    executor = RuntimeWorkflowExecutor(
        dependencies,
        main_runner=main_runner_never_called,
    )

    output = [
        item async for item in executor(clarification_request())
    ]

    assert len(service.calls) == 1

    # 读图服务拿到的是同一份请求：澄清上下文与图片一起传下去。
    assert service.calls[0].clarification_context is not None
    assert len(service.calls[0].images) == 1

    assert len(output) == 1
    assert isinstance(output[0], VisionAnalysisResult)
    assert output[0].analysis.status == "needs_reupload"

    assert repository.requests == []
    assert events == ["analyze"]
    assert memory_service.requests == []


@pytest.mark.asyncio
async def test_run_main_workflow_clarification_uses_composed_question(
    monkeypatch,
):
    """
    适配器在构造 AgentState 时就写定三段问题文本。

    构造之后再覆盖 question 会让"先建状态、后补问题"的两条路径
    看到不同的问题；这里直接断言构造完成后的那一份。
    """
    captured: list[Any] = []

    async def fake_core_stream(**kwargs: Any):
        captured.append(kwargs["state"])
        yield "answer"

    monkeypatch.setattr(
        "services.runtime_executor.run_agent_core_stream",
        fake_core_stream,
    )

    repository = FakeContextRepository()
    dependencies = empty_dependencies(repository).main
    request = clarification_request()
    analysis = vision_analysis("sufficient")

    output = [
        item
        async for item in run_main_workflow(
            request=request,
            context=main_context(),
            dependencies=dependencies,
            vision_analysis=analysis,
        )
    ]

    assert output == ["answer"]

    state = captured[0]
    compact = analysis.model_dump_json(exclude_none=True)

    assert state.question == (
        f"用户原始问题：\n{CLARIFICATION_SOURCE_QUESTION}\n\n"
        f"用户补充的澄清回答：\n{CLARIFICATION_ANSWER}\n\n"
        f"系统生成的结构化图片分析：\n{compact}\n\n"
        f"{VISION_EVIDENCE_RULES}"
    )
    assert state.runtime_vision_context == compact
    assert state.request_id == request.request_id

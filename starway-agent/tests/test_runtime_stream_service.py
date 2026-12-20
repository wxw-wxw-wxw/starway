"""
Agent Runtime NDJSON 流式编排服务测试。

测试不连接真实模型、数据库、Redis 或向量库。
"""

import asyncio
import json
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any

import pytest
from loguru import logger

from core.logger import LOG_DIR

from contracts.agent_runtime import (
    MAX_DELTA_BYTES,
    MAX_MAIN_ANSWER_LENGTH,
    MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
    MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
    MAX_SIDE_ANSWER_LENGTH,
    AgentRuntimeRequest,
    AgentRuntimeReviewEvaluationOutput,
    AgentRuntimeReviewGenerationOutput,
    AgentRuntimeVisionAnalysis,
    validate_agent_runtime_event,
    validate_agent_runtime_event_for_mode,
)
from services.runtime_stream_service import (
    RuntimeStreamService,
    RuntimeStructuredCompletion,
    RuntimeWorkflowExecutionError,
    uses_pin_drift_notice,
)
from services.vision_analysis_service import (
    VisionAnalysisResult,
)


VISION_IMAGE_IDS = (
    "99999999-9999-4999-8999-999999999999",
    "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
    "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
)

VISION_SHA256 = "0123456789abcdef" * 4

VISION_FETCH_URL = (
    "https://objects.test/vision/one.png?sig=fixed"
)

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
    count: int = 1,
) -> dict[str, Any]:
    """
    构造三种状态各自的最小合法结构化视觉分析。

    count 必须与请求图片数一致：协议校验要求事件里的
    id／ordinal 与请求图片逐项相等。
    """
    has_content = status != "needs_reupload"

    images: list[dict[str, Any]] = []

    for ordinal in range(1, count + 1):
        images.append(
            {
                "id": VISION_IMAGE_IDS[ordinal - 1],
                "ordinal": ordinal,
                "transcribed_text": (
                    "题干与图形转写文本"
                    if has_content
                    else ""
                ),
                "observations": (
                    [
                        {
                            "text": "题干写明 AB 垂直于 CD",
                            "evidence_source": (
                                "explicit_text"
                            ),
                            "confidence": 0.9,
                        }
                    ]
                    if has_content
                    else []
                ),
                "quality_issues": [],
            }
        )

    payload: dict[str, Any] = {
        "schema_version": "1",
        "status": status,
        "images": images,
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
                "image_ids": list(VISION_IMAGE_IDS[:count]),
            }
        ]

    else:
        payload["reupload_reason"] = (
            "图片过于模糊，无法可靠识别题目。"
        )
        payload["uncertainties"] = [
            {
                "description": "题干区域模糊",
                "image_ids": list(VISION_IMAGE_IDS[:count]),
            }
        ]

    return payload


def vision_analysis(
    status: str = "sufficient",
    count: int = 1,
) -> AgentRuntimeVisionAnalysis:
    """构造一份经过协议校验的结构化视觉分析。"""
    return AgentRuntimeVisionAnalysis.model_validate(
        vision_analysis_payload(status, count)
    )


def vision_result(
    status: str = "sufficient",
    count: int = 1,
) -> VisionAnalysisResult:
    """
    构造一份完整的读图结果。

    四个来源字段都填成可辨识的固定值，用来证明流服务在转换点把
    analysis 与来源事实一起写进协议 1.3 的视觉事件。repaired 固定
    为 True，任何"漏掉 repaired 就用默认 False"的实现都会被顶出来。
    """
    return VisionAnalysisResult(
        analysis=vision_analysis(status, count),
        model_name="vision-test-model",
        prompt_version="vision-prompt-v1",
        persistence_schema_version="2026-09-vision-1",
        repaired=True,
    )


def build_runtime_request(
    *,
    mode: str = "main",
    deadline_at: datetime | None = None,
    images: int = 0,
) -> AgentRuntimeRequest:
    """
    构造 main 或 side 模式的合法 Runtime 请求。

    images 只用于 main 模式的图片请求，
    默认 0 时生成的请求与纯文字路径完全一致。
    """
    if deadline_at is None:
        deadline_at = (
            datetime.now(UTC)
            + timedelta(minutes=5)
        )

    is_side = mode == "side"

    payload: dict[str, Any] = {
        "contract_version": "1.5",
        "request_id": (
            f"runtime-{mode}-request"
        ),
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
            "id": (
                "33333333-3333-4333-8333-333333333333"
            ),
            "subject": "physics",
            "education_stage": "high",
        },
        "message": {
            "id": (
                "44444444-4444-4444-8444-444444444444"
            ),
            "sequence_number": 11,
            "content": "请解释动量守恒定律。",
        },
        "context_policy": {
            "before_sequence": 11,
            "history_turn_limit": (
                3 if is_side else 10
            ),
            "memory_enabled": False,
        },
        "anchor_message_id": (
            "55555555-5555-4555-8555-555555555555"
            if is_side
            else None
        ),
        "side_thread_id": (
            "66666666-6666-4666-8666-666666666666"
            if is_side
            else None
        ),
        "locale": "zh-CN",
        "deadline_at": (
            deadline_at.isoformat()
        ),
    }

    if images:
        payload["images"] = [
            vision_image_payload(ordinal)
            for ordinal in range(1, images + 1)
        ]

    return AgentRuntimeRequest.model_validate(payload)


async def collect_events(
    service: RuntimeStreamService,
    request: AgentRuntimeRequest,
    *,
    mode: str | None = None,
) -> list[dict[str, Any]]:
    """
    消费完整 NDJSON 流，并校验每一行都符合事件契约。

    传入 mode 时额外做模式化校验：复习模式的 completed
    必须携带对应结构，main/side 必须没有 output。
    """
    events: list[dict[str, Any]] = []

    async for line in service.stream(request):
        payload = json.loads(line)

        validate_agent_runtime_event(
            payload
        )

        if mode is not None:
            validate_agent_runtime_event_for_mode(
                payload,
                mode,
            )

        events.append(payload)

    return events


def build_review_request(
    *,
    mode: str = "review_generate",
    deadline_at: datetime | None = None,
) -> AgentRuntimeRequest:
    """构造复习模式的合法 Runtime 请求。"""
    if deadline_at is None:
        deadline_at = (
            datetime.now(UTC)
            + timedelta(minutes=5)
        )

    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": (
                f"runtime-{mode}-request"
            ),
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
                "id": (
                    "33333333-3333-4333-8333-333333333333"
                ),
                "subject": "math",
                "education_stage": "high",
            },
            "anchor_message_id": None,
            "review_session_id": (
                "77777777-7777-4777-8777-777777777777"
            ),
            "review_item_id": (
                "88888888-8888-4888-8888-888888888888"
            ),
            "locale": "zh-CN",
            "deadline_at": (
                deadline_at.isoformat()
            ),
        }
    )


def review_generation_output() -> (
    AgentRuntimeReviewGenerationOutput
):
    """构造一份带隐藏答案的复习出题结构。"""
    return AgentRuntimeReviewGenerationOutput.model_validate(
        {
            "question": "解方程 3x - 4 = 11，并写出检验步骤。",
            "standard_answer": (
                "移项得 3x = 15，x = 5；"
                "检验 3×5-4=11 成立。"
            ),
            "grading_rules": {
                "version": 1,
                "items": [
                    {"criterion": "移项正确", "points": 2},
                ],
            },
            "difficulty": "medium",
        }
    )


def review_evaluation_output() -> (
    AgentRuntimeReviewEvaluationOutput
):
    """构造一份带内部理由的复习评价结构。"""
    return AgentRuntimeReviewEvaluationOutput.model_validate(
        {
            "result": "passed",
            "confidence": 0.9,
            "feedback": "移项和结论都正确。",
            "reason": "关键步骤与参考答案一致。",
        }
    )


class FakePinDriftDetector:
    def __init__(self, result=None, error: Exception | None = None):
        self.result = result
        self.error = error
        self.requests = []

    async def assess(self, request):
        self.requests.append(request)
        if self.error is not None:
            raise self.error
        return self.result


@pytest.mark.parametrize(
    "mode",
    [
        "main",
        "side",
    ],
)
async def test_runtime_stream_completes_main_and_side(
    mode: str,
):
    """
    main 和 side 应共享相同的成功事件协议。
    """
    received_modes: list[str] = []

    async def fake_executor(request):
        received_modes.append(request.mode)

        yield "第一段"
        yield "第二段"

    service = RuntimeStreamService(
        fake_executor
    )

    request = build_runtime_request(
        mode=mode
    )

    events = await collect_events(
        service,
        request,
    )

    assert received_modes == [mode]

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "progress",
        "delta",
        "delta",
        "completed",
    ]

    assert events[0]["stage"] == "planning"

    assert (
        events[1]["stage"]
        == "generating_answer"
    )

    assert [
        event["content"]
        for event in events
        if event["type"] == "delta"
    ] == [
        "第一段",
        "第二段",
    ]

    assert all(
        event["request_id"]
        == request.request_id
        for event in events
    )


@pytest.mark.parametrize("mode", ["main", "side"])
async def test_runtime_stream_emits_pin_drift_notice_before_terminal(mode: str):
    async def fake_executor(request):
        await asyncio.sleep(0.01)
        yield "正常回答"

    detector = FakePinDriftDetector("pin_drift")
    service = RuntimeStreamService(
        fake_executor,
        pin_drift_detector=detector,
    )
    request = build_runtime_request(mode=mode)

    events = await collect_events(service, request)

    notice = next(
        event for event in events if event["type"] == "notice"
    )
    assert notice == {
        "type": "notice",
        "request_id": request.request_id,
        "code": "pin_drift",
    }
    assert events.index(notice) < next(
        index
        for index, event in enumerate(events)
        if event["type"] == "completed"
    )
    assert detector.requests == [request]


async def test_runtime_stream_emits_related_signal_without_exposing_detector_details():
    async def fake_executor(request):
        yield "回答"

    detector = FakePinDriftDetector("pin_related")
    service = RuntimeStreamService(
        fake_executor,
        pin_drift_detector=detector,
    )

    events = await collect_events(service, build_runtime_request())

    notice = next(
        event for event in events if event["type"] == "notice"
    )
    assert set(notice) == {"type", "request_id", "code"}
    assert notice["code"] == "pin_related"
    assert "score" not in notice
    assert "reason" not in notice
    assert events[-1]["type"] == "completed"


async def test_runtime_stream_detector_failure_does_not_fail_answer():
    async def fake_executor(request):
        yield "回答继续正常生成"

    detector = FakePinDriftDetector(
        error=RuntimeError("不得泄露的检测异常")
    )
    service = RuntimeStreamService(
        fake_executor,
        pin_drift_detector=detector,
    )

    events = await collect_events(service, build_runtime_request())

    assert [event["type"] for event in events][-1] == "completed"
    assert not any(event["type"] in {"notice", "error"} for event in events)
    assert "不得泄露的检测异常" not in json.dumps(events, ensure_ascii=False)


async def test_runtime_stream_does_not_wait_indefinitely_for_pin_drift():
    async def fake_executor(request):
        yield "快速回答"

    class SlowPinDriftDetector:
        async def assess(self, request):
            await asyncio.sleep(1)
            return "pin_drift"

    service = RuntimeStreamService(
        fake_executor,
        pin_drift_detector=SlowPinDriftDetector(),
        pin_drift_final_wait_seconds=0.01,
    )

    events = await collect_events(service, build_runtime_request())

    assert events[-1]["type"] == "completed"
    assert not any(event["type"] == "notice" for event in events)


async def test_runtime_stream_splits_utf8_delta_safely():
    """
    超过 8 KiB 的中文片段必须按字符边界切分。
    """
    answer = (
        "题"
        * (
            MAX_DELTA_BYTES // 3
            + 20
        )
    )

    async def fake_executor(request):
        yield answer

    service = RuntimeStreamService(
        fake_executor
    )

    events = await collect_events(
        service,
        build_runtime_request(),
    )

    deltas = [
        event["content"]
        for event in events
        if event["type"] == "delta"
    ]

    assert len(deltas) >= 2
    assert "".join(deltas) == answer

    assert all(
        len(delta.encode("utf-8"))
        <= MAX_DELTA_BYTES
        for delta in deltas
    )

    assert events[-1]["type"] == "completed"


async def test_runtime_stream_emits_heartbeat_while_waiting():
    """
    工作流长时间没有输出时应定期发送心跳。
    """
    async def slow_executor(request):
        await asyncio.sleep(0.05)

        yield "等待后得到的回答"

    service = RuntimeStreamService(
        slow_executor,
        heartbeat_interval_seconds=0.01,
    )

    events = await collect_events(
        service,
        build_runtime_request(),
    )

    event_types = [
        event["type"]
        for event in events
    ]

    assert "heartbeat" in event_types

    first_heartbeat_index = (
        event_types.index("heartbeat")
    )

    generating_index = next(
        index
        for index, event in enumerate(events)
        if (
            event["type"] == "progress"
            and event["stage"]
            == "generating_answer"
        )
    )

    assert (
        first_heartbeat_index
        < generating_index
    )

    assert events[-1]["type"] == "completed"


@pytest.mark.parametrize(
    (
        "raised_error",
        "expected_code",
        "expected_message",
        "expected_retryable",
    ),
    [
        (
            RuntimeWorkflowExecutionError(
                code="answer_generation_failed",
                safe_message=(
                    "AI 回答生成失败，请稍后重试"
                ),
                retryable=True,
            ),
            "answer_generation_failed",
            "AI 回答生成失败，请稍后重试",
            True,
        ),
        (
            RuntimeError(
                "不允许返回给 Go 的内部异常"
            ),
            "agent_runtime_failed",
            "AI 服务暂时不可用，请稍后重试",
            True,
        ),
    ],
    ids=[
        "known_safe_error",
        "unexpected_internal_error",
    ],
)
async def test_runtime_stream_maps_errors_safely(
    raised_error: Exception,
    expected_code: str,
    expected_message: str,
    expected_retryable: bool,
):
    """
    已知错误保留安全语义，
    未知错误不得泄露内部异常内容。
    """
    async def failing_executor(request):
        raise raised_error

        if False:
            yield ""

    service = RuntimeStreamService(
        failing_executor
    )

    events = await collect_events(
        service,
        build_runtime_request(),
    )

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "error",
    ]

    error_event = events[-1]

    assert (
        error_event["code"]
        == expected_code
    )

    assert (
        error_event["message"]
        == expected_message
    )

    assert (
        error_event["retryable"]
        is expected_retryable
    )

    serialized_events = json.dumps(
        events,
        ensure_ascii=False,
    )

    assert (
        "不允许返回给 Go 的内部异常"
        not in serialized_events
    )


@pytest.mark.parametrize(
    (
        "mode",
        "answer_limit",
    ),
    [
        (
            "main",
            MAX_MAIN_ANSWER_LENGTH,
        ),
        (
            "side",
            MAX_SIDE_ANSWER_LENGTH,
        ),
    ],
)
async def test_runtime_stream_rejects_oversized_answer(
    mode: str,
    answer_limit: int,
):
    """
    main 和 side 应分别执行自己的回答总长度限制。
    """
    async def oversized_executor(request):
        yield "a" * (answer_limit + 1)

    service = RuntimeStreamService(
        oversized_executor
    )

    events = await collect_events(
        service,
        build_runtime_request(
            mode=mode
        ),
    )

    assert events[0]["type"] == "progress"
    assert events[-1]["type"] == "error"

    assert (
        events[-1]["code"]
        == "answer_too_large"
    )

    assert (
        events[-1]["retryable"]
        is False
    )

    assert not any(
        event["type"] == "completed"
        for event in events
    )


async def test_runtime_stream_rejects_expired_deadline():
    """
    请求开始前已经过期时不得启动工作流。
    """
    executor_called = False

    async def forbidden_executor(request):
        nonlocal executor_called

        executor_called = True

        if False:
            yield ""

    request = build_runtime_request(
        deadline_at=(
            datetime.now(UTC)
            - timedelta(seconds=1)
        )
    )

    service = RuntimeStreamService(
        forbidden_executor
    )

    events = await collect_events(
        service,
        request,
    )

    assert executor_called is False

    assert len(events) == 1
    assert events[0]["type"] == "error"

    assert (
        events[0]["code"]
        == "deadline_exceeded"
    )


async def test_runtime_stream_cancels_workflow_at_deadline():
    """
    运行期间达到截止时间时，
    应取消仍在执行的工作流任务。
    """
    executor_cancelled = asyncio.Event()

    async def blocking_executor(request):
        try:
            await asyncio.sleep(5)

            yield "不应输出"

        finally:
            executor_cancelled.set()

    request = build_runtime_request(
        deadline_at=(
            datetime.now(UTC)
            + timedelta(milliseconds=100)
        )
    )

    service = RuntimeStreamService(
        blocking_executor,
        heartbeat_interval_seconds=1,
    )

    events = await collect_events(
        service,
        request,
    )

    assert executor_cancelled.is_set()

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "error",
    ]

    assert (
        events[-1]["code"]
        == "deadline_exceeded"
    )

    assert not any(
        event["type"] == "completed"
        for event in events
    )


async def test_runtime_stream_cancels_workflow_when_consumer_closes():
    """
    Go 断开连接并关闭事件流后，
    后台工作流任务也必须被取消。
    """
    executor_started = asyncio.Event()
    executor_cancelled = asyncio.Event()
    never_complete = asyncio.Event()

    async def blocking_executor(request):
        executor_started.set()

        try:
            await never_complete.wait()

            yield "不应输出"

        finally:
            executor_cancelled.set()

    service = RuntimeStreamService(
        blocking_executor
    )

    event_stream = service.stream(
        build_runtime_request()
    )

    first_line = await anext(event_stream)
    first_event = json.loads(first_line)

    assert first_event["type"] == "progress"
    assert first_event["stage"] == "planning"

    await asyncio.wait_for(
        executor_started.wait(),
        timeout=1,
    )

    await event_stream.aclose()

    await asyncio.wait_for(
        executor_cancelled.wait(),
        timeout=1,
    )

    assert executor_cancelled.is_set()


async def test_runtime_stream_rejects_empty_answer():
    """
    工作流正常结束但没有生成文本时，
    不能发送 completed。
    """
    async def empty_executor(request):
        if False:
            yield ""

    service = RuntimeStreamService(
        empty_executor
    )

    events = await collect_events(
        service,
        build_runtime_request(),
    )

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "error",
    ]

    assert (
        events[-1]["code"]
        == "answer_generation_failed"
    )

    assert not any(
        event["type"] == "completed"
        for event in events
    )


@pytest.mark.parametrize(
    ("mode", "public_text", "hidden"),
    [
        (
            "review_generate",
            "解方程 3x - 4 = 11，并写出检验步骤。",
            ("移项得 3x = 15", "criterion"),
        ),
        (
            "review_evaluate",
            "移项和结论都正确。",
            ("关键步骤与参考答案一致",),
        ),
    ],
)
async def test_runtime_stream_completes_review_modes_with_structured_output(
    mode: str,
    public_text: str,
    hidden: tuple[str, ...],
):
    """
    复习运行只把公开题面或公开反馈放进 delta，
    隐藏结构只出现在内部 completed 的 output 里。
    """
    async def review_executor(request):
        assert request.mode == mode

        if mode == "review_generate":
            output = review_generation_output()
        else:
            output = review_evaluation_output()

        yield public_text
        yield RuntimeStructuredCompletion(output=output)

    service = RuntimeStreamService(review_executor)
    request = build_review_request(mode=mode)

    lines = [
        line async for line in service.stream(request)
    ]
    events = []

    for line in lines:
        payload = json.loads(line)

        validate_agent_runtime_event(payload)
        validate_agent_runtime_event_for_mode(
            payload,
            mode,
        )

        events.append(payload)

    # 隐藏字段只允许出现在受限的内部 completed 载荷里。
    for line, event in zip(lines, events):
        if event["type"] == "completed":
            continue

        for secret in hidden:
            assert secret not in line

    assert [
        event["type"] for event in events
    ] == [
        "progress",
        "progress",
        "delta",
        "completed",
    ]

    assert [
        event["content"]
        for event in events
        if event["type"] == "delta"
    ] == [public_text]

    # 隐藏字段只能出现在 completed 的内部载荷里。
    assert not any(
        "output" in event
        for event in events[:-1]
    )

    public_field = (
        "question"
        if mode == "review_generate"
        else "feedback"
    )
    assert events[-1]["output"][public_field] == public_text


async def test_runtime_stream_rejects_output_on_main_mode():
    """
    main 的成功事件不允许携带结构化输出，
    否则 G7 的字节级协议会被静默改变。
    """
    async def main_executor(request):
        yield "主线回答"
        yield RuntimeStructuredCompletion(
            output=review_generation_output()
        )

    service = RuntimeStreamService(main_executor)

    events = await collect_events(
        service,
        build_runtime_request(mode="main"),
        mode="main",
    )

    assert events[-1]["type"] == "error"
    assert events[-1]["code"] == "agent_runtime_failed"
    assert events[-1]["retryable"] is True
    assert not any(
        event["type"] == "completed"
        for event in events
    )


async def test_runtime_stream_rejects_completion_for_other_review_mode():
    """
    评价运行拿到出题结构时必须失败，不能写出错误模式载荷。
    """
    async def mismatched_executor(request):
        yield "移项和结论都正确。"
        yield RuntimeStructuredCompletion(
            output=review_generation_output()
        )

    service = RuntimeStreamService(mismatched_executor)

    events = await collect_events(
        service,
        build_review_request(mode="review_evaluate"),
        mode="review_evaluate",
    )

    assert events[-1]["type"] == "error"
    assert events[-1]["code"] == "agent_runtime_failed"
    assert not any(
        event["type"] == "completed"
        for event in events
    )


async def test_runtime_stream_rejects_duplicate_structured_completion():
    """
    一次运行只允许一个结构化完成载荷。
    """
    async def duplicated_executor(request):
        yield "移项和结论都正确。"
        yield RuntimeStructuredCompletion(
            output=review_evaluation_output()
        )
        yield RuntimeStructuredCompletion(
            output=review_evaluation_output()
        )

    service = RuntimeStreamService(duplicated_executor)

    events = await collect_events(
        service,
        build_review_request(mode="review_evaluate"),
        mode="review_evaluate",
    )

    assert [
        event["type"] for event in events
    ] == [
        "progress",
        "progress",
        "delta",
        "error",
    ]

    assert events[-1]["code"] == "agent_runtime_failed"


async def test_runtime_stream_requires_public_delta_for_review():
    """
    复习运行也必须产生公开文本：只有结构化结果
    没有公开题面或公开反馈时不得发送 completed。
    """
    async def silent_executor(request):
        if False:
            yield ""
        yield RuntimeStructuredCompletion(
            output=review_evaluation_output()
        )

    service = RuntimeStreamService(silent_executor)

    events = await collect_events(
        service,
        build_review_request(mode="review_evaluate"),
        mode="review_evaluate",
    )

    assert events[-1]["type"] == "error"
    assert events[-1]["code"] == "answer_generation_failed"
    assert not any(
        event["type"] == "completed"
        for event in events
    )


@pytest.mark.parametrize(
    ("mode", "answer_limit"),
    [
        (
            "review_generate",
            MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
        ),
        (
            "review_evaluate",
            MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
        ),
    ],
)
async def test_runtime_stream_rejects_oversized_review_text(
    mode: str,
    answer_limit: int,
):
    """
    复习模式按公开题面或公开反馈的上限限制 delta 总长度。
    """
    async def oversized_executor(request):
        yield "a" * (answer_limit + 1)

    service = RuntimeStreamService(
        oversized_executor
    )

    events = await collect_events(
        service,
        build_review_request(mode=mode),
        mode=mode,
    )

    assert events[-1]["type"] == "error"
    assert events[-1]["code"] == "answer_too_large"
    assert events[-1]["retryable"] is False


@pytest.mark.parametrize(
    ("mode", "code", "safe_message"),
    [
        (
            "review_generate",
            "review_timeout",
            "复习模型响应超时，可以重新发起本次复习",
        ),
        (
            "review_evaluate",
            "review_context_unavailable",
            "复习内容暂时不可用，请稍后重试",
        ),
        (
            "review_evaluate",
            "review_state_invalid",
            "本题当前不能评价，请重新打开复习",
        ),
    ],
)
async def test_runtime_stream_maps_review_errors_safely(
    mode: str,
    code: str,
    safe_message: str,
):
    """复习错误按稳定代码和安全文案返回，不泄露内部原因。"""
    async def failing_executor(request):
        raise RuntimeWorkflowExecutionError(
            code=code,
            safe_message=safe_message,
            retryable=True,
        )
        yield "不会输出"

    service = RuntimeStreamService(failing_executor)

    events = await collect_events(
        service,
        build_review_request(mode=mode),
        mode=mode,
    )

    assert events[-1]["type"] == "error"
    assert events[-1]["code"] == code
    assert events[-1]["message"] == safe_message
    assert events[-1]["retryable"] is True


async def test_runtime_stream_skips_pin_drift_for_review_modes():
    """
    复习运行复用同一条流，但不得产生 Pin 偏离提醒。
    """
    detector = FakePinDriftDetector(result="pin_drift")

    async def review_executor(request):
        await asyncio.sleep(0.01)
        yield "移项和结论都正确。"
        yield RuntimeStructuredCompletion(
            output=review_evaluation_output()
        )

    service = RuntimeStreamService(
        review_executor,
        pin_drift_detector=detector,
    )

    events = await collect_events(
        service,
        build_review_request(mode="review_evaluate"),
        mode="review_evaluate",
    )

    assert detector.requests == []
    assert not any(
        event["type"] == "notice"
        for event in events
    )
    assert events[-1]["type"] == "completed"

    # main/side 仍然照常检测。
    assert uses_pin_drift_notice("main") is True
    assert uses_pin_drift_notice("side") is True
    assert uses_pin_drift_notice("review_generate") is False
    assert uses_pin_drift_notice("review_evaluate") is False


async def test_runtime_stream_cancels_review_workflow_when_consumer_closes():
    """
    Go 取消复习运行后，模型任务必须收到取消，不留下悬挂调用。
    """
    executor_started = asyncio.Event()
    executor_cancelled = asyncio.Event()
    never_complete = asyncio.Event()

    async def blocking_review_executor(request):
        executor_started.set()

        try:
            await never_complete.wait()
            yield "不应输出"
        finally:
            executor_cancelled.set()

    service = RuntimeStreamService(
        blocking_review_executor
    )

    event_stream = service.stream(
        build_review_request(mode="review_evaluate")
    )

    first_event = json.loads(
        await anext(event_stream)
    )
    assert first_event["type"] == "progress"

    await asyncio.wait_for(
        executor_started.wait(),
        timeout=1,
    )

    await event_stream.aclose()

    await asyncio.wait_for(
        executor_cancelled.wait(),
        timeout=1,
    )

    assert executor_cancelled.is_set()


async def test_runtime_stream_image_request_starts_with_analyzing_images():
    """
    图片请求以 analyzing_images 开始，
    sufficient 之后才补发 planning，然后才允许出现回答文本。
    """
    async def image_executor(request):
        await asyncio.sleep(0.01)
        yield vision_result("sufficient", count=2)
        yield "角 x 是 60 度。"

    service = RuntimeStreamService(image_executor)

    events = await collect_events(
        service,
        build_runtime_request(images=2),
        mode="main",
    )

    assert [
        (event["type"], event.get("stage"))
        for event in events
    ] == [
        ("progress", "analyzing_images"),
        ("vision_analysis", None),
        ("progress", "planning"),
        ("progress", "generating_answer"),
        ("delta", None),
        ("completed", None),
    ]


async def test_runtime_stream_text_request_keeps_planning_stage():
    """
    纯文字请求的行为逐字符不变：仍然以 planning 开始，
    且整条流里没有任何视觉事件。
    """
    async def text_executor(request):
        await asyncio.sleep(0.01)
        yield "动量守恒定律的内容。"

    service = RuntimeStreamService(text_executor)

    events = await collect_events(
        service,
        build_runtime_request(),
        mode="main",
    )

    assert events[0]["type"] == "progress"
    assert events[0]["stage"] == "planning"

    assert not any(
        event["type"] == "vision_analysis"
        for event in events
    )

    assert events[-1]["type"] == "completed"


async def test_runtime_stream_emits_heartbeat_while_analyzing_images():
    """
    读图较慢时仍按心跳间隔发送 heartbeat，且事件顺序固定。

    读图完成时机由 Future 精确控制：只有在真的观察到一条
    heartbeat 之后才放行视觉结果，不使用 sleep 猜测竞态。
    """
    release_vision = (
        asyncio.get_running_loop().create_future()
    )

    async def slow_image_executor(request):
        await release_vision

        yield vision_result("sufficient")
        yield "角 x 是 60 度。"

    service = RuntimeStreamService(
        slow_image_executor,
        heartbeat_interval_seconds=0.01,
    )

    request = build_runtime_request(
        images=1,
        # 有界 deadline：一旦读图期间不再发心跳，这里会在数秒内
        # 收到 deadline_exceeded 并快速失败，而不是挂到默认 5 分钟。
        deadline_at=(
            datetime.now(UTC) + timedelta(seconds=5)
        ),
    )

    events: list[dict[str, Any]] = []

    stream = service.stream(request)

    # 第一条进度必须是 analyzing_images：图片请求先过读图闸门。
    events.append(json.loads(await anext(stream)))

    assert events[0]["type"] == "progress"
    assert events[0]["stage"] == "analyzing_images"

    # 读图尚未完成，事件队列为空，因此第二条只能是等待期心跳。
    events.append(json.loads(await anext(stream)))

    assert events[1]["type"] == "heartbeat"

    # 观察到心跳之后才放行读图，保证心跳确实落在分析阶段内。
    release_vision.set_result(None)

    async for line in stream:
        events.append(json.loads(line))

    # 心跳允许重复出现，这里把它过滤掉后逐项比对其余事件的确切顺序。
    non_heartbeat = [
        event
        for event in events
        if event["type"] != "heartbeat"
    ]

    assert [
        (event["type"], event.get("stage"))
        for event in non_heartbeat
    ] == [
        ("progress", "analyzing_images"),
        ("vision_analysis", None),
        ("progress", "planning"),
        ("progress", "generating_answer"),
        ("delta", None),
        ("completed", None),
    ]

    assert all(
        event["type"] == "heartbeat"
        for event in events[1:2]
    )

    assert all(
        event["request_id"] == request.request_id
        for event in events
    )


async def test_runtime_stream_vision_event_carries_source_fields():
    """
    任务 11 契约：视觉事件恰好七个键，analysis 与四个来源字段同生共死。

    新鲜分析与复用分析走同一条转换路径：来源事实原样发给 Go，
    由 Go 持久化，并据此判断后续重试能否复用。
    """
    async def image_executor(request):
        yield vision_result("sufficient")
        yield "角 x 是 60 度。"

    service = RuntimeStreamService(image_executor)

    request = build_runtime_request(images=1)

    lines = [
        line
        async for line in service.stream(request)
    ]

    payloads = [json.loads(line) for line in lines]

    vision_events = [
        payload
        for payload in payloads
        if payload["type"] == "vision_analysis"
    ]

    assert len(vision_events) == 1

    assert set(vision_events[0]) == {
        "type",
        "request_id",
        "analysis",
        "model_name",
        "prompt_version",
        "persistence_schema_version",
        "repaired",
    }

    assert (
        vision_events[0]["request_id"]
        == request.request_id
    )

    assert [
        image["id"]
        for image in vision_events[0]["analysis"]["images"]
    ] == [VISION_IMAGE_IDS[0]]

    # 来源事实逐项来自完整的 VisionAnalysisResult，而不是配置默认值：
    # repaired 为 True 时线上字节也必须是 true。
    assert vision_events[0]["model_name"] == "vision-test-model"
    assert (
        vision_events[0]["prompt_version"]
        == "vision-prompt-v1"
    )
    assert (
        vision_events[0]["persistence_schema_version"]
        == "2026-09-vision-1"
    )
    assert vision_events[0]["repaired"] is True

    # 来源字段只在视觉事件这一行出现，其他行不得夹带。
    assert "".join(lines).count('"model_name"') == 1


@pytest.mark.parametrize(
    "status",
    [
        "needs_clarification",
        "needs_reupload",
    ],
)
async def test_runtime_stream_non_sufficient_completes_without_delta(
    status: str,
):
    """
    非充分状态是唯一允许"没有 delta 也正常完成"的主线分支。

    这条分支上不补发 planning：Go 依据视觉事件直接给出
    澄清或重新上传提示。
    """
    async def short_circuit_executor(request):
        yield vision_result(status)

    service = RuntimeStreamService(
        short_circuit_executor
    )

    events = await collect_events(
        service,
        build_runtime_request(images=1),
        mode="main",
    )
    assert [
        (event["type"], event.get("stage"))
        for event in events
    ] == [
        ("progress", "analyzing_images"),
        ("vision_analysis", None),
        ("completed", None),
    ]

    assert (
        events[1]["analysis"]["status"] == status
    )

    assert not any(
        event["type"] == "delta"
        for event in events
    )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("reported_total", "expected_terminal"),
    [(11, "error"), (5, "completed")],
)
async def test_production_factory_executor_stream_preserves_non_sufficient_budget_terminal(
    reported_total: int,
    expected_terminal: str,
):
    """正式工厂→执行器→流服务保留非充分图片的预算终态与正常对照。"""
    from agent.dual_path.budget import RunBudgetLimits, VerificationReserve
    from agent.dual_path.runtime_factory import DualPathRequestFactory
    from agent.dual_path.usage import ModelTokenEstimate, ReportedModelUsage
    from services.runtime_executor import (
        DualPathWorkflowDependencies,
        RuntimeWorkflowExecutor,
    )
    from tests.test_runtime_executor import FakeContextRepository, empty_dependencies

    session_holder = []
    initial_calls = []
    context_repository = FakeContextRepository()

    async def context_loader(_request):
        raise AssertionError("non-sufficient image must stop before context load")

    async def runner(_session, _prepared, _on_step):
        raise AssertionError("non-sufficient image must stop before domain runner")

    async def initial_vision(session, request):
        initial_calls.append(request.images)
        assert factory.session_for(request.run_id, request) is session
        session_holder.append(session)
        reservation = session.budget.reserve_model_request(
            purpose="work",
            estimate=ModelTokenEstimate(input_tokens=1, output_reserve_tokens=1),
        )
        session.budget.confirm(reservation)
        session.budget.settle_model_request(
            reservation,
            ReportedModelUsage(total_tokens=reported_total),
        )
        return vision_result("needs_clarification")

    factory = DualPathRequestFactory(
        context_loader=context_loader,
        runner=runner,
        enabled=True,
        initial_vision=initial_vision,
        limits=RunBudgetLimits(max_total_tokens=10),
        verification_reserve=VerificationReserve(
            model_requests=0, tool_calls=0, tokens=0
        ),
    )
    dependencies = empty_dependencies(context_repository)
    dependencies.dual_path = DualPathWorkflowDependencies(request_factory=factory)
    service = RuntimeStreamService(RuntimeWorkflowExecutor(dependencies))

    request = build_runtime_request(images=1).model_copy(
        update={"execution_selection": "dual_path"}
    )
    events = await collect_events(
        service,
        request,
        mode="main",
    )

    assert [event["type"] for event in events] == [
        "progress", "vision_analysis", expected_terminal
    ]
    if expected_terminal == "error":
        assert events[-1]["code"] == "token_overdrawn"
    assert not (
        expected_terminal == "error"
        and any(event["type"] == "completed" for event in events)
    )
    assert context_repository.requests == []
    assert len(session_holder) == 1
    assert len(initial_calls) == 1
    snapshot = session_holder[0].budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == reported_total
    assert snapshot.in_flight_tokens == 0
    assert snapshot.closed_reason == (
        "token_overdrawn" if reported_total > 10 else "closed"
    )


async def test_runtime_stream_rejects_vision_result_for_text_request():
    """
    非图片请求收到视觉结果时必须失败关闭。
    """
    async def confused_executor(request):
        yield vision_result("sufficient")
        yield "不应输出"

    service = RuntimeStreamService(confused_executor)

    events = await collect_events(
        service,
        build_runtime_request(),
        mode="main",
    )

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "error",
    ]

    assert (
        events[-1]["code"]
        == "agent_runtime_failed"
    )


async def test_runtime_stream_rejects_missing_vision_result_for_image_request():
    """
    图片请求在视觉闸门放行前输出文本时必须失败关闭。
    """
    async def skipping_executor(request):
        yield "不应输出的回答"

    service = RuntimeStreamService(skipping_executor)

    events = await collect_events(
        service,
        build_runtime_request(images=1),
        mode="main",
    )

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "error",
    ]

    assert (
        events[-1]["code"]
        == "agent_runtime_failed"
    )

    assert not any(
        event["type"] == "delta"
        for event in events
    )


async def test_runtime_stream_rejects_duplicate_vision_result():
    """
    一次运行只允许一条视觉结果，重复即内部协议错误。
    """
    async def duplicated_executor(request):
        yield vision_result("sufficient")
        yield vision_result("sufficient")
        yield "角 x 是 60 度。"

    service = RuntimeStreamService(
        duplicated_executor
    )

    events = await collect_events(
        service,
        build_runtime_request(images=1),
        mode="main",
    )

    vision_events = [
        event
        for event in events
        if event["type"] == "vision_analysis"
    ]

    assert len(vision_events) == 1

    assert events[-1]["type"] == "error"

    assert (
        events[-1]["code"]
        == "agent_runtime_failed"
    )


async def test_runtime_stream_rejects_text_after_non_sufficient_vision():
    """
    非充分结果之后继续输出文本时必须失败关闭。
    """
    async def overrunning_executor(request):
        yield vision_result("needs_reupload")
        yield "不应输出的回答"

    service = RuntimeStreamService(
        overrunning_executor
    )

    events = await collect_events(
        service,
        build_runtime_request(images=1),
        mode="main",
    )

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "vision_analysis",
        "error",
    ]

    assert (
        events[-1]["code"]
        == "agent_runtime_failed"
    )


async def test_runtime_stream_rejects_mismatched_vision_event():
    """
    视觉事件必须与原请求图片逐项一致：
    id／ordinal 不匹配时不得写出该事件。
    """
    async def mismatched_executor(request):
        yield vision_result("sufficient", count=1)
        yield "角 x 是 60 度。"

    service = RuntimeStreamService(
        mismatched_executor
    )

    events = await collect_events(
        service,
        build_runtime_request(images=2),
        mode="main",
    )

    assert not any(
        event["type"] == "vision_analysis"
        for event in events
    )

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "error",
    ]

    assert (
        events[-1]["code"]
        == "agent_runtime_failed"
    )


async def test_runtime_stream_defers_pin_drift_until_sufficient():
    """
    图片主线在 sufficient 视觉结果之后才启动 Pin 检测，
    并且仍然保证 notice 出现在终止事件之前。
    """
    detector = FakePinDriftDetector(result="pin_drift")

    async def image_executor(request):
        await asyncio.sleep(0.01)
        yield vision_result("sufficient")
        await asyncio.sleep(0.01)
        yield "角 x 是 60 度。"

    service = RuntimeStreamService(
        image_executor,
        pin_drift_detector=detector,
    )

    request = build_runtime_request(images=1)

    events = await collect_events(
        service,
        request,
        mode="main",
    )

    assert len(detector.requests) == 1
    assert detector.requests[0] is request

    notice_indexes = [
        index
        for index, event in enumerate(events)
        if event["type"] == "notice"
    ]

    vision_index = next(
        index
        for index, event in enumerate(events)
        if event["type"] == "vision_analysis"
    )

    # 读图阶段不得产生任何 Pin 事件：notice 只能出现在视觉事件之后。
    assert len(notice_indexes) == 1
    assert notice_indexes[0] > vision_index

    assert (
        events[notice_indexes[0]]["code"]
        == "pin_drift"
    )

    assert events[-1]["type"] == "completed"


@pytest.mark.parametrize(
    "status",
    [
        "needs_clarification",
        "needs_reupload",
    ],
)
async def test_runtime_stream_never_starts_pin_drift_for_non_sufficient(
    status: str,
):
    """
    非充分状态不进入回答阶段，因此 Pin 检测调用次数为零。
    """
    detector = FakePinDriftDetector(result="pin_drift")

    async def short_circuit_executor(request):
        yield vision_result(status)

    service = RuntimeStreamService(
        short_circuit_executor,
        pin_drift_detector=detector,
    )

    events = await collect_events(
        service,
        build_runtime_request(images=1),
        mode="main",
    )

    assert detector.requests == []

    assert not any(
        event["type"] == "notice"
        for event in events
    )

    assert events[-1]["type"] == "completed"


async def test_runtime_stream_vision_failure_never_starts_pin_drift():
    """
    读图技术失败时只回一条可重试错误，且从不启动 Pin 检测。

    图片请求在分析阶段就失败，因此不会出现 planning、delta 或
    completed，Pin 检测调用次数必须为零。
    """
    detector = FakePinDriftDetector(result="pin_drift")

    async def failing_image_executor(request):
        raise RuntimeWorkflowExecutionError(
            code="vision_image_unavailable",
            safe_message="图片内容校验失败，请重试",
            retryable=True,
        )

        yield "不会输出"

    service = RuntimeStreamService(
        failing_image_executor,
        pin_drift_detector=detector,
    )

    events = await collect_events(
        service,
        build_runtime_request(images=1),
        mode="main",
    )

    assert events[0]["type"] == "progress"
    assert events[0]["stage"] == "analyzing_images"

    # 恰好两条事件：分析阶段进度加一条终止错误。
    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "error",
    ]

    assert events[-1]["code"] == "vision_image_unavailable"
    assert (
        events[-1]["message"]
        == "图片内容校验失败，请重试"
    )
    assert events[-1]["retryable"] is True

    assert detector.requests == []

    assert not any(
        event["type"] in {"notice", "delta", "completed"}
        for event in events
    )

    assert not any(
        event["type"] == "progress"
        and event["stage"] == "planning"
        for event in events
    )


async def test_runtime_stream_cancels_image_workflow_while_analyzing():
    """
    读图期间 Go 关闭事件流时：producer 收到取消，
    尚未启动的 Pin 检测不会被创建，也不发送迟到的视觉事件。
    """
    executor_started = asyncio.Event()
    executor_cancelled = asyncio.Event()
    never_complete = asyncio.Event()

    async def blocking_image_executor(request):
        executor_started.set()

        try:
            await never_complete.wait()
            yield vision_result("sufficient")

        finally:
            executor_cancelled.set()

    detector = FakePinDriftDetector(result="pin_drift")

    service = RuntimeStreamService(
        blocking_image_executor,
        pin_drift_detector=detector,
    )

    event_stream = service.stream(
        build_runtime_request(images=1)
    )

    first_event = json.loads(
        await anext(event_stream)
    )

    assert first_event["type"] == "progress"
    assert first_event["stage"] == "analyzing_images"

    await asyncio.wait_for(
        executor_started.wait(),
        timeout=1,
    )

    await event_stream.aclose()

    await asyncio.wait_for(
        executor_cancelled.wait(),
        timeout=1,
    )

    assert executor_cancelled.is_set()
    assert detector.requests == []


async def test_runtime_stream_cancels_image_workflow_at_deadline():
    """
    截止时间在读图期间到达时：只回一条可重试超时，
    取消 producer，不补发视觉事件或 completed。
    """
    executor_cancelled = asyncio.Event()

    async def blocking_image_executor(request):
        try:
            await asyncio.sleep(5)
            yield vision_result("sufficient")

        finally:
            executor_cancelled.set()

    detector = FakePinDriftDetector(result="pin_drift")

    service = RuntimeStreamService(
        blocking_image_executor,
        heartbeat_interval_seconds=1,
        pin_drift_detector=detector,
    )

    events = await collect_events(
        service,
        build_runtime_request(
            images=1,
            deadline_at=(
                datetime.now(UTC)
                + timedelta(milliseconds=100)
            ),
        ),
    )

    assert executor_cancelled.is_set()
    assert detector.requests == []

    assert [
        event["type"]
        for event in events
    ] == [
        "progress",
        "error",
    ]

    assert (
        events[0]["stage"] == "analyzing_images"
    )

    assert (
        events[-1]["code"]
        == "deadline_exceeded"
    )

    assert events[-1]["retryable"] is True


# =============================================================================
# 异常日志泄露防护：合成敏感标记
# =============================================================================

# 合成敏感标记：只在本测试内构造，任何真实输入里都不存在。
#
# 两个标记覆盖两条实际泄露通道：
#   * 消息标记进异常文本与异常参数——回显异常文本就会泄露；
#   * 局部标记只存在于抛出点的栈帧局部变量里——只有展开栈帧才会出现。
# 两者都不含真实数据，命中即可判定日志被写脏。
LOG_LEAK_MESSAGE_MARKER = "SYNTHETIC_MESSAGE_MARKER_9f3c1a"
LOG_LEAK_LOCAL_MARKER = "SYNTHETIC_LOCAL_MARKER_4b7d2e"


class loguru_capture:
    """
    在真实 loguru logger 上临时挂 sink，收集真正会被写出的日志文本。

    必须挂在真实 logger 上：core.logger 在导入时 logger.remove() 并自建
    stdout／文件 sink，pytest 的 caplog 看不到这些记录，用 caplog 断言
    等于什么都没测。

    sink 显式使用 diagnose=False、backtrace=False，与 core.logger 里两个
    生产 sink 的当前口径一致（该配置由 tests/test_exception_log_leak_guard.py
    的 test_production_log_sinks_disable_diagnose_and_backtrace 钉住）。

    注意口径的边界：关掉这两个开关只挡住"栈帧局部变量"这一层，异常原文
    （str(exc)）仍会随消息落盘——即使 format 里没有 {exception}，loguru 也会
    自动补上回溯文本。因此"标记会不会被写出来"由调用点是否回显异常原文决定，
    本 sink 的判定口径与真实落盘完全一致。
    """

    def __init__(self) -> None:
        self._texts: list[str] = []
        self._exception_flags: list[bool] = []
        self._sink_id: int | None = None

    def __enter__(self):
        def sink(message: Any) -> None:
            self._texts.append(str(message))
            self._exception_flags.append(
                message.record["exception"] is not None
            )

        self._sink_id = logger.add(
            sink,
            format="{message}",
            level="DEBUG",
            colorize=False,
            diagnose=False,
            backtrace=False,
        )
        return self

    def __exit__(self, *exc_info: Any) -> bool:
        if self._sink_id is not None:
            logger.remove(self._sink_id)
            self._sink_id = None
        return False

    @property
    def text(self) -> str:
        return "\n".join(self._texts)

    @property
    def attached_exception_count(self) -> int:
        """附加了异常对象的记录条数；不为零就说明会渲染回溯。"""
        return sum(
            1 for flag in self._exception_flags if flag
        )


def _loguru_log_snapshot() -> dict[Path, int]:
    """记录当前日志文件及大小，用于只读取本次新增的字节。"""
    return {
        path: path.stat().st_size
        for path in Path(LOG_DIR).glob("runtime_app_*.log")
    }


def _loguru_log_delta(before: dict[Path, int]) -> str:
    """读取快照之后新写入的日志正文（含新出现的文件）。"""
    text = ""

    for path in Path(LOG_DIR).glob("runtime_app_*.log"):
        start = before.get(path, 0)
        size = path.stat().st_size

        if size <= start:
            continue

        with path.open("rb") as handle:
            handle.seek(start)
            text += handle.read().decode(
                "utf-8",
                errors="replace",
            )

    return text


def _raise_with_synthetic_markers() -> None:
    """抛出携带合成标记的异常：文本与局部变量两处都带标记。"""
    local_payload = LOG_LEAK_LOCAL_MARKER  # noqa: F841

    raise RuntimeError(
        f"内部异常文本 {LOG_LEAK_MESSAGE_MARKER} "
        f"局部快照 {local_payload}"
    )


async def test_runtime_stream_failure_log_carries_no_sensitive_marker():
    """
    Runtime 异常路径写出的真实日志不得包含本轮输入或内部细节。

    断言三件事：
      1. 生产代码走出的日志里没有消息标记与局部变量标记；
      2. 该记录根本没有附加异常对象——没有回溯可渲染，也就没有局部变量；
      3. 记录里仍然带着可用的安全分类：请求编号、稳定错误码、异常类型名。

    末尾用一段正向对照证明采集不是空转：同一条通道在旧写法下确实会把
    两个标记全部写出来，所以"缺席"是修复的结果，不是采不到。
    """
    async def failing_executor(request):
        _raise_with_synthetic_markers()

        if False:
            yield ""

    service = RuntimeStreamService(failing_executor)

    request = build_runtime_request()

    before = _loguru_log_snapshot()

    with loguru_capture() as capture:
        events = await collect_events(service, request)

    # 业务行为不受影响：仍然是 progress + error 两帧。
    assert [
        event["type"] for event in events
    ] == [
        "progress",
        "error",
    ]

    assert events[-1]["code"] == "agent_runtime_failed"

    # 1. 真实 logger 上没有任何一条记录带这两个标记。
    assert LOG_LEAK_MESSAGE_MARKER not in capture.text
    assert LOG_LEAK_LOCAL_MARKER not in capture.text

    # 2. 结构上就没有异常对象被附加：回溯与局部变量无从渲染。
    assert capture.attached_exception_count == 0

    # 3. 安全分类齐全，出故障时仍可定位。
    assert request.request_id in capture.text
    assert "unclassified" in capture.text
    assert "RuntimeError" in capture.text

    # 同样的判定口径落到真实日志文件上：本次新增的正文里不得出现标记。
    written = _loguru_log_delta(before)

    assert LOG_LEAK_MESSAGE_MARKER not in written
    assert LOG_LEAK_LOCAL_MARKER not in written

    # 正向对照：旧写法（logger.exception）会把标记连同局部变量一起写出来。
    # 这条对照证明上面的"缺席"是修复的结果，而不是采集或写入本身失效。
    with loguru_capture() as control:
        try:
            _raise_with_synthetic_markers()
        except RuntimeError:
            logger.exception("模拟修复前的异常日志")

    assert LOG_LEAK_MESSAGE_MARKER in control.text
    assert LOG_LEAK_LOCAL_MARKER in control.text
    assert control.attached_exception_count == 1


async def test_runtime_stream_failure_log_keeps_known_safe_error_code():
    """
    已知运行错误走同一路径时，日志回它自己的安全错误码。

    safe_message 是给用户看的文案，异常类型名同样不含数据。
    """
    async def failing_executor(request):
        raise RuntimeWorkflowExecutionError(
            code="answer_generation_failed",
            safe_message=(
                "AI 回答生成失败，请稍后重试"
            ),
            retryable=True,
        )

        if False:
            yield ""

    service = RuntimeStreamService(failing_executor)

    request = build_runtime_request()

    with loguru_capture() as capture:
        events = await collect_events(service, request)

    assert events[-1]["code"] == "answer_generation_failed"

    assert request.request_id in capture.text
    assert "answer_generation_failed" in capture.text
    assert "RuntimeWorkflowExecutionError" in capture.text

    # 安全错误码分支同样不附加异常对象。
    assert capture.attached_exception_count == 0


async def test_runtime_stream_classifies_only_fixed_model_client_codes():
    from agent.dual_path.model_client import ModelClientError

    async def known_failure_executor(request):
        raise ModelClientError(
            "SYNTHETIC_PRIVATE_MODEL_ERROR_TEXT",
            code="model_output_truncated",
            records=(),
        )
        if False:
            yield ""

    request = build_runtime_request()
    with loguru_capture() as capture:
        events = await collect_events(RuntimeStreamService(known_failure_executor), request)
    assert events[-1]["code"] == "model_output_truncated"
    assert events[-1]["message"] == "本次回答达到输出长度限制，请重试"
    assert events[-1]["retryable"] is True
    assert "model_output_truncated" in capture.text
    assert "ModelClientError" in capture.text
    assert "SYNTHETIC_PRIVATE_MODEL_ERROR_TEXT" not in capture.text
    assert capture.attached_exception_count == 0

    class ForeignCodedError(RuntimeError):
        code = "SYNTHETIC_PRIVATE_FOREIGN_CODE"

    async def foreign_failure_executor(request):
        raise ForeignCodedError("SYNTHETIC_PRIVATE_FOREIGN_TEXT")
        if False:
            yield ""

    request = build_runtime_request()
    with loguru_capture() as capture:
        events = await collect_events(RuntimeStreamService(foreign_failure_executor), request)
    assert events[-1]["code"] == "agent_runtime_failed"
    assert "unclassified" in capture.text
    assert "SYNTHETIC_PRIVATE_FOREIGN_CODE" not in capture.text
    assert "SYNTHETIC_PRIVATE_FOREIGN_TEXT" not in capture.text

    ForeignCodedError.code = "model_output_truncated"
    events = await collect_events(RuntimeStreamService(foreign_failure_executor), request)
    assert events[-1]["code"] == "agent_runtime_failed"

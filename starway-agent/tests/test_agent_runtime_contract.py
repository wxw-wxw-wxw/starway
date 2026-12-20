"""
Go 与 Python Agent Runtime 内部通信契约测试。
"""

import json
from typing import Any

import pytest
from pydantic import ValidationError

from contracts.agent_runtime import (
    AGENT_RUNTIME_CONTRACT_VERSION,
    MAX_CLARIFICATION_ANSWER_LENGTH,
    MAX_DELTA_BYTES,
    MAX_MAIN_QUESTION_LENGTH,
    MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
    MAX_RUNTIME_IMAGES,
    MAX_RUNTIME_IMAGE_DIMENSION,
    MAX_RUNTIME_IMAGE_SIZE_BYTES,
    MAX_RUNTIME_IMAGES_TOTAL_SIZE_BYTES,
    MAX_VISION_ANALYSIS_BYTES,
    MAX_VISION_CLARIFICATION_QUESTION_LENGTH,
    MAX_VISION_COMBINED_PROBLEM_TEXT_LENGTH,
    MAX_VISION_CROSS_IMAGE_NOTES,
    MAX_VISION_ITEM_TEXT_LENGTH,
    MAX_VISION_OBSERVATIONS_PER_IMAGE,
    MAX_VISION_QUALITY_ISSUES_PER_IMAGE,
    MAX_VISION_REUPLOAD_REASON_LENGTH,
    MAX_VISION_SOURCE_VERSION_LENGTH,
    MAX_VISION_TRANSCRIBED_TEXT_LENGTH,
    MAX_VISION_UNCERTAINTIES,
    AgentRuntimeImage,
    AgentRuntimeMainResultOutput,
    AgentRuntimeProgressEvent,
    AgentRuntimeReusableVisionAnalysis,
    AgentRuntimeRequest,
    AgentRuntimeStep,
    AgentRuntimeVisionAnalysis,
    AgentRuntimeVisionAnalysisEvent,
    agent_runtime_event_adapter,
    validate_agent_runtime_event,
    validate_agent_runtime_event_for_mode,
    validate_agent_runtime_event_for_request,
)


# Go 侧 contract_test.go 使用同一份字面量：
# Go 断言自己恰好编出这些字节，Python 断言能原样解析。
REVIEW_GENERATE_REQUEST_JSON = (
    '{"contract_version":"1.5",'
    '"request_id":"review-generate-1",'
    '"run_id":"11111111-1111-4111-8111-111111111111",'
    '"mode":"review_generate",'
    '"user":{"id":"22222222-2222-4222-8222-222222222222",'
    '"role":"student"},'
    '"conversation":{"id":'
    '"33333333-3333-4333-8333-333333333333",'
    '"subject":"physics","education_stage":"high"},'
    '"side_thread_id":null,'
    '"anchor_message_id":null,'
    '"review_session_id":"77777777-7777-4777-8777-777777777777",'
    '"review_item_id":"88888888-8888-4888-8888-888888888888",'
    '"locale":"zh-CN",'
    '"deadline_at":"2026-09-15T20:00:00+08:00"}'
)

# Python Runtime 实际写出的黄金事件，Go 侧用同一份字面量做解码验证。
REVIEW_GENERATE_COMPLETED_EVENT_JSON = (
    '{"request_id":"review-generate-1",'
    '"type":"completed",'
    '"output":{"question":"解方程 2x + 3 = 7，并写出检验步骤。",'
    '"standard_answer":"x = 2",'
    '"grading_rules":{"steps":[{"id":"solve","points":1},'
    '{"id":"check","points":1}]},'
    '"difficulty":"medium"}}'
)

REVIEW_EVALUATE_COMPLETED_EVENT_JSON = (
    '{"request_id":"review-evaluate-1",'
    '"type":"completed",'
    '"output":{"result":"passed","confidence":0.92,'
    '"feedback":"解答完整，检验步骤正确。",'
    '"reason":"两步都正确，可以判定通过。"}}'
)


def valid_review_request_payload(
    mode: str = "review_generate",
) -> dict[str, Any]:
    """
    返回一份合法的复习运行请求。
    """
    payload = json.loads(
        REVIEW_GENERATE_REQUEST_JSON
    )
    payload["mode"] = mode
    payload["request_id"] = f"{mode}-1"

    return payload


def valid_generation_output_payload() -> dict[str, Any]:
    """
    返回一份合法的隐藏出题结构。
    """
    return {
        "question": "解方程 2x + 3 = 7。",
        "standard_answer": "x = 2",
        "grading_rules": {
            "steps": [
                {"id": "solve", "points": 1},
            ]
        },
        "difficulty": "medium",
    }


def valid_evaluation_output_payload() -> dict[str, Any]:
    """
    返回一份合法的隐藏评价结构。
    """
    return {
        "result": "passed",
        "confidence": 0.92,
        "feedback": "解答完整，检验步骤正确。",
        "reason": "两步都正确，可以判定通过。",
    }


def valid_main_request_payload() -> dict[
    str,
    Any,
]:
    """
    返回一份相互独立的合法主回答请求。
    """
    return {
        "contract_version": "1.5",
        "request_id": "request-001",
        "run_id": (
            "11111111-1111-4111-8111-111111111111"
        ),
        "mode": "main",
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
            "history_turn_limit": 10,
            "memory_enabled": False,
        },
        "anchor_message_id": None,
        "locale": "zh-CN",
        "deadline_at": (
            "2026-09-08T20:00:00+08:00"
        ),
    }


def test_agent_runtime_request_accepts_main():
    """
    应接受字段完整的主回答请求。
    """
    request = AgentRuntimeRequest.model_validate(
        valid_main_request_payload()
    )

    assert request.contract_version == "1.5"
    assert request.mode == "main"
    assert request.user.role == "student"
    assert request.conversation.subject == "physics"
    assert request.anchor_message_id is None
    assert request.deadline_at.tzinfo is not None
    assert request.memory_search_mode == "off"


@pytest.mark.parametrize("mode", ["off", "auto", "force"])
def test_agent_runtime_request_accepts_memory_search_mode(mode: str):
    payload = valid_main_request_payload()
    payload["memory_search_mode"] = mode

    request = AgentRuntimeRequest.model_validate(payload)

    assert request.memory_search_mode == mode


def test_agent_runtime_request_rejects_unknown_memory_search_mode():
    payload = valid_main_request_payload()
    payload["memory_search_mode"] = "sometimes"

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_request_accepts_side():
    """
    应接受带锚点且历史范围不超过三轮的旁路请求。
    """
    payload = valid_main_request_payload()

    payload["mode"] = "side"
    payload["anchor_message_id"] = (
        "55555555-5555-4555-8555-555555555555"
    )
    payload["side_thread_id"] = (
        "66666666-6666-4666-8666-666666666666"
    )
    payload["context_policy"][
        "history_turn_limit"
    ] = 3
    payload["message"]["content"] = (
        "这个公式中的负号从哪里来？"
    )

    request = AgentRuntimeRequest.model_validate(
        payload
    )

    assert request.mode == "side"
    assert request.anchor_message_id is not None
    assert request.side_thread_id is not None


@pytest.mark.parametrize("mode", ["off", "auto", "force"])
def test_agent_runtime_request_accepts_side_memory_search_mode(
    mode: str,
):
    """旁路契约也接受用户为本次请求选择的检索策略。"""
    payload = valid_main_request_payload()
    payload["mode"] = "side"
    payload["memory_search_mode"] = mode
    payload["anchor_message_id"] = (
        "55555555-5555-4555-8555-555555555555"
    )
    payload["side_thread_id"] = (
        "66666666-6666-4666-8666-666666666666"
    )
    payload["context_policy"]["history_turn_limit"] = 3

    request = AgentRuntimeRequest.model_validate(payload)

    assert request.mode == "side"
    assert request.memory_search_mode == mode


@pytest.mark.parametrize(
    ("path", "invalid_value"),
    [
        (("mode",), "background"),
        (("user", "role"), "admin"),
        (
            ("conversation", "subject"),
            "chemistry",
        ),
        (
            (
                "conversation",
                "education_stage",
            ),
            "university",
        ),
        (("locale",), "en-US"),
    ],
)
def test_agent_runtime_request_rejects_invalid_enums(
    path: tuple[str, ...],
    invalid_value: str,
):
    """
    应拒绝协议白名单之外的枚举值。
    """
    payload = valid_main_request_payload()

    target: dict[str, Any] = payload

    for key in path[:-1]:
        target = target[key]

    target[path[-1]] = invalid_value

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(
            payload
        )


def test_agent_runtime_request_rejects_unknown_version():
    """
    应拒绝双方尚未支持的协议版本。
    """
    payload = valid_main_request_payload()
    payload["contract_version"] = "2.0"

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(
            payload
        )


@pytest.mark.parametrize(
    ("mode", "anchor_message_id"),
    [
        (
            "main",
            "55555555-5555-4555-8555-555555555555",
        ),
        ("side", None),
    ],
)
def test_agent_runtime_request_rejects_invalid_anchor(
    mode: str,
    anchor_message_id: str | None,
):
    """
    main 不得带锚点，side 必须带锚点。
    """
    payload = valid_main_request_payload()
    payload["mode"] = mode
    payload["anchor_message_id"] = (
        anchor_message_id
    )

    if mode == "side":
        payload["context_policy"][
            "history_turn_limit"
        ] = 3

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(
            payload
        )


def test_agent_runtime_request_rejects_main_side_thread():
    """
    main 模式不能携带旁路线程编号。
    """
    payload = valid_main_request_payload()
    payload["side_thread_id"] = (
        "66666666-6666-4666-8666-666666666666"
    )

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_request_rejects_side_without_thread():
    """
    side 模式必须同时携带锚点和旁路线程编号。
    """
    payload = valid_main_request_payload()
    payload["mode"] = "side"
    payload["anchor_message_id"] = (
        "55555555-5555-4555-8555-555555555555"
    )
    payload["context_policy"][
        "history_turn_limit"
    ] = 3
    payload["memory_search_mode"] = "auto"

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    ("mode", "content"),
    [
        ("main", "   "),
        ("main", "题" * 20_001),
        ("side", "题" * 5_001),
    ],
    ids=[
        "blank_main_question",
        "main_question_too_long",
        "side_question_too_long",
    ],

)
def test_agent_runtime_request_rejects_invalid_question(
    mode: str,
    content: str,
):
    """
    应拒绝空问题和超过对应模式上限的问题。
    """
    payload = valid_main_request_payload()
    payload["mode"] = mode
    payload["message"]["content"] = content

    if mode == "side":
        payload["anchor_message_id"] = (
            "55555555-5555-4555-8555-555555555555"
        )
        payload["context_policy"][
            "history_turn_limit"
        ] = 3

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(
            payload
        )


def test_agent_runtime_request_rejects_unknown_side_memory_search_mode():
    payload = valid_main_request_payload()
    payload["mode"] = "side"
    payload["anchor_message_id"] = (
        "55555555-5555-4555-8555-555555555555"
    )
    payload["side_thread_id"] = (
        "66666666-6666-4666-8666-666666666666"
    )
    payload["context_policy"]["history_turn_limit"] = 3
    payload["memory_search_mode"] = "sometimes"

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    ("mode", "history_limit", "memory_enabled"),
    [
        ("main", 11, False),
        ("side", 4, False),
        ("main", 10, True),
    ],
)
def test_agent_runtime_request_rejects_invalid_context_policy(
    mode: str,
    history_limit: int,
    memory_enabled: bool,
):
    """
    应限制历史轮数，并禁止在 G6 阶段开启记忆。
    """
    payload = valid_main_request_payload()
    payload["mode"] = mode
    payload["context_policy"][
        "history_turn_limit"
    ] = history_limit
    payload["context_policy"][
        "memory_enabled"
    ] = memory_enabled

    if mode == "side":
        payload["anchor_message_id"] = (
            "55555555-5555-4555-8555-555555555555"
        )

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(
            payload
        )


def test_agent_runtime_request_rejects_naive_deadline():
    """
    截止时间必须包含明确时区。
    """
    payload = valid_main_request_payload()
    payload["deadline_at"] = (
        "2026-09-08T20:00:00"
    )

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(
            payload
        )


@pytest.mark.parametrize(
    "change",
    [
        "missing_required_field",
        "unknown_field",
        "padded_request_id",
    ],
)
def test_agent_runtime_request_rejects_invalid_shape(
    change: str,
):
    """
    应拒绝缺少字段、未知字段和未清理的请求编号。
    """
    payload = valid_main_request_payload()

    if change == "missing_required_field":
        del payload["run_id"]
    elif change == "unknown_field":
        payload["model_name"] = "some-model"
    else:
        payload["request_id"] = " request-001 "

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(
            payload
        )


@pytest.mark.parametrize(
    ("payload", "expected_type"),
    [
        (
            {
                "type": "progress",
                "request_id": "request-001",
                "stage": "planning",
            },
            "progress",
        ),
        (
            {
                "type": "delta",
                "request_id": "request-001",
                "content": "首先分析题目条件。",
            },
            "delta",
        ),
        (
            {
                "type": "completed",
                "request_id": "request-001",
            },
            "completed",
        ),
        (
            {
                "type": "error",
                "request_id": "request-001",
                "code": "model_unavailable",
                "message": "AI 服务暂时不可用",
                "retryable": True,
            },
            "error",
        ),
        (
            {
                "type": "heartbeat",
                "request_id": "request-001",
            },
            "heartbeat",
        ),
    ],
)
def test_agent_runtime_event_accepts_known_events(
    payload: dict[str, Any],
    expected_type: str,
):
    """
    应识别五种 Python 内部事件。
    """
    event = validate_agent_runtime_event(
        payload
    )

    assert event.type == expected_type


@pytest.mark.parametrize(
    "payload",
    [
        {
            "type": "reasoning_step",
            "request_id": "request-001",
            "content": "隐藏推理内容",
        },
        {
            "type": "completed",
            "request_id": "request-001",
            "unexpected": True,
        },
        {
            "request_id": "request-001",
        },
    ],
)
def test_agent_runtime_event_rejects_invalid_shape(
    payload: dict[str, Any],
):
    """
    应拒绝未知事件、未知字段和缺少事件类型。
    """
    with pytest.raises(ValidationError):
        validate_agent_runtime_event(
            payload
        )


def test_agent_runtime_delta_uses_utf8_byte_limit():
    """
    delta 上限必须按 UTF-8 字节数计算，而不是字符数。
    """
    accepted = validate_agent_runtime_event(
        {
            "type": "delta",
            "request_id": "request-001",
            "content": "a" * MAX_DELTA_BYTES,
        }
    )

    assert accepted.type == "delta"

    with pytest.raises(ValidationError):
        validate_agent_runtime_event(
            {
                "type": "delta",
                "request_id": "request-001",
                # 一个汉字在 UTF-8 中占三个字节。
                "content": "中" * 2_731,
            }
        )


def test_agent_runtime_delta_allows_whitespace():
    """
    空格和换行可能是 Markdown 的必要片段，不能被删除。
    """
    event = validate_agent_runtime_event(
        {
            "type": "delta",
            "request_id": "request-001",
            "content": "\n",
        }
    )

    assert event.content == "\n"


@pytest.mark.parametrize(
    "payload",
    [
        {
            "type": "error",
            "request_id": "request-001",
            "code": "MODEL-ERROR",
            "message": "模型调用失败",
            "retryable": True,
        },
        {
            "type": "error",
            "request_id": "request-001",
            "code": "model_error",
            "message": "   ",
            "retryable": True,
        },
        {
            "type": "error",
            "request_id": "request-001",
            "code": "model_error",
            "message": "错" * 2_001,
            "retryable": True,
        },
    ],
    ids=[
        "invalid_error_code",
        "blank_error_message",
        "error_message_too_long",
    ],
)
def test_agent_runtime_error_rejects_unsafe_shape(
    payload: dict[str, Any],
):
    """
    错误码和安全错误消息必须符合协议格式。
    """
    with pytest.raises(ValidationError):
        validate_agent_runtime_event(
            payload
        )


def test_agent_runtime_contract_version_is_1_4():
    """
    Go 与 Python 必须配套切到 1.5，不做静默兼容。
    """
    assert AGENT_RUNTIME_CONTRACT_VERSION == "1.5"


@pytest.mark.parametrize(
    "version",
    ["1.0", "1.1", "1.2", "1.3", "2.0"],
)
def test_agent_runtime_request_rejects_legacy_and_unknown_versions(
    version: str,
):
    """
    升级后的协议不再接受 1.2 与更早的请求，也不维护兼容分支。

    半升级的 Go 后端会在这里被直接拒绝：版本严格匹配，
    缺省值不构成兼容。主线与复习两条请求路径都必须拒绝。
    """
    for payload in (
        valid_main_request_payload(),
        valid_review_request_payload(),
    ):
        payload["contract_version"] = version

        with pytest.raises(ValidationError):
            AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "mode",
    ["review_generate", "review_evaluate"],
)
def test_agent_runtime_request_accepts_review_modes(mode: str):
    """
    应接受只带复习会话和题目编号的复习请求。
    """
    request = AgentRuntimeRequest.model_validate(
        valid_review_request_payload(mode)
    )

    assert request.mode == mode
    assert request.message is None
    assert request.context_policy is None
    assert request.side_thread_id is None
    assert request.anchor_message_id is None
    assert str(request.review_session_id) == (
        "77777777-7777-4777-8777-777777777777"
    )
    assert str(request.review_item_id) == (
        "88888888-8888-4888-8888-888888888888"
    )


def test_agent_runtime_review_request_golden_json():
    """
    Go 写出的黄金复习请求必须能被原样解析。
    """
    request = AgentRuntimeRequest.model_validate_json(
        REVIEW_GENERATE_REQUEST_JSON
    )

    assert request.contract_version == "1.5"
    assert request.mode == "review_generate"
    assert request.run_id is not None


@pytest.mark.parametrize(
    "mutate",
    [
        pytest.param(
            lambda payload: payload.pop(
                "review_session_id"
            ),
            id="missing_review_session",
        ),
        pytest.param(
            lambda payload: payload.pop(
                "review_item_id"
            ),
            id="missing_review_item",
        ),
        pytest.param(
            lambda payload: payload.update(
                {"review_session_id": "not-a-uuid"}
            ),
            id="invalid_review_session",
        ),
        pytest.param(
            lambda payload: payload.update(
                {
                    "message": {
                        "id": (
                            "44444444-4444-4444-"
                            "8444-444444444444"
                        ),
                        "sequence_number": 1,
                        "content": "请出一道题",
                    }
                }
            ),
            id="forged_message",
        ),
        pytest.param(
            lambda payload: payload.update(
                {
                    "context_policy": {
                        "before_sequence": 1,
                        "history_turn_limit": 10,
                        "memory_enabled": False,
                    }
                }
            ),
            id="forged_context_policy",
        ),
        pytest.param(
            lambda payload: payload.update(
                {
                    "side_thread_id": (
                        "66666666-6666-4666-"
                        "8666-666666666666"
                    )
                }
            ),
            id="forged_side_thread",
        ),
        pytest.param(
            lambda payload: payload.update(
                {
                    "anchor_message_id": (
                        "55555555-5555-4555-"
                        "8555-555555555555"
                    )
                }
            ),
            id="forged_anchor",
        ),
        pytest.param(
            lambda payload: payload.update(
                {"review_session_id": None}
            ),
            id="null_review_session",
        ),
    ],
)
def test_agent_runtime_review_request_rejects_invalid_fields(
    mutate,
):
    """
    复习请求缺少编号或伪造 main/side 字段时必须被拒绝。
    """
    payload = valid_review_request_payload()
    mutate(payload)

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "mode",
    ["main", "side"],
)
def test_agent_runtime_conversation_request_rejects_review_fields(
    mode: str,
):
    """
    主线与旁路不接受复习会话和题目编号。
    """
    payload = valid_main_request_payload()
    payload["mode"] = mode
    payload["review_session_id"] = (
        "77777777-7777-4777-8777-777777777777"
    )
    payload["review_item_id"] = (
        "88888888-8888-4888-8888-888888888888"
    )

    if mode == "side":
        payload["anchor_message_id"] = (
            "55555555-5555-4555-8555-555555555555"
        )
        payload["side_thread_id"] = (
            "66666666-6666-4666-8666-666666666666"
        )
        payload["context_policy"][
            "history_turn_limit"
        ] = 3

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_main_request_requires_message_and_policy():
    """
    主线缺少 message 或 context_policy 时必须被拒绝。
    """
    for key in ("message", "context_policy"):
        payload = valid_main_request_payload()
        payload.pop(key)

        with pytest.raises(ValidationError):
            AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_generation_output_golden_json():
    """
    Runtime 写出的出题事件必须与黄金 JSON 完全一致。
    """
    event = validate_agent_runtime_event(
        json.loads(
            REVIEW_GENERATE_COMPLETED_EVENT_JSON
        )
    )

    assert (
        agent_runtime_event_adapter.dump_json(event).decode(
            "utf-8"
        )
        == REVIEW_GENERATE_COMPLETED_EVENT_JSON
    )


def test_agent_runtime_evaluation_output_golden_json():
    """
    Runtime 写出的评价事件必须与黄金 JSON 完全一致。
    """
    event = validate_agent_runtime_event(
        json.loads(
            REVIEW_EVALUATE_COMPLETED_EVENT_JSON
        )
    )

    assert (
        agent_runtime_event_adapter.dump_json(event).decode(
            "utf-8"
        )
        == REVIEW_EVALUATE_COMPLETED_EVENT_JSON
    )


@pytest.mark.parametrize("mode", ["main", "side"])
def test_agent_runtime_conversation_completed_event_has_no_output(
    mode: str,
):
    """
    main/side 的回答仍只由 delta 累积，completed 不携带 output。
    """
    payload = {
        "type": "completed",
        "request_id": "request-001",
    }

    event = validate_agent_runtime_event_for_mode(
        payload,
        mode,
    )

    assert event.type == "completed"
    assert event.output is None

    # 序列化后不能多出 output 字段：main/side 的黄金事件
    # 必须与升级前逐字节一致。
    assert (
        agent_runtime_event_adapter.dump_json(event).decode(
            "utf-8"
        )
        == '{"request_id":"request-001","type":"completed"}'
    )


def test_agent_runtime_review_completed_event_requires_output():
    """
    复习模式的 completed 必须携带 output。
    """
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_mode(
            {
                "type": "completed",
                "request_id": "request-001",
            },
            "review_generate",
        )


def test_agent_runtime_conversation_completed_event_rejects_output():
    """
    main/side 的 completed 出现结构化输出时必须被拒绝。
    """
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_mode(
            {
                "type": "completed",
                "request_id": "request-001",
                "output": valid_generation_output_payload(),
            },
            "main",
        )


@pytest.mark.parametrize(
    ("mode", "output", "expected"),
    [
        (
            "review_generate",
            valid_generation_output_payload(),
            True,
        ),
        (
            "review_evaluate",
            valid_evaluation_output_payload(),
            True,
        ),
        (
            "review_generate",
            valid_evaluation_output_payload(),
            False,
        ),
        (
            "review_evaluate",
            valid_generation_output_payload(),
            False,
        ),
        ("review_generate", None, False),
        ("review_evaluate", None, False),
        ("main", valid_generation_output_payload(), False),
        ("side", valid_evaluation_output_payload(), False),
        ("main", None, True),
        ("side", None, True),
    ],
)
def test_agent_runtime_completed_output_matches_mode(
    mode: str,
    output: dict[str, Any] | None,
    expected: bool,
):
    """
    completed.output 的类型必须与运行模式一致。
    """
    payload: dict[str, Any] = {
        "type": "completed",
        "request_id": "request-001",
    }

    if output is not None:
        payload["output"] = output

    if expected:
        event = validate_agent_runtime_event_for_mode(
            payload,
            mode,
        )
        assert event.type == "completed"
        return

    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_mode(
            payload,
            mode,
        )


@pytest.mark.parametrize(
    "output",
    [
        pytest.param(
            {
                "question": "题目",
                "standard_answer": "答案",
                "grading_rules": {},
                "difficulty": "medium",
                "unexpected": True,
            },
            id="unknown_output_field",
        ),
        pytest.param(
            {
                "question": "题目",
                "standard_answer": "答案",
                "grading_rules": {},
            },
            id="missing_difficulty",
        ),
        pytest.param(
            {
                "question": "   ",
                "standard_answer": "答案",
                "grading_rules": {},
                "difficulty": "medium",
            },
            id="blank_question",
        ),
        pytest.param(
            {
                "question": "题"
                * (MAX_REVIEW_OUTPUT_QUESTION_LENGTH + 1),
                "standard_answer": "答案",
                "grading_rules": {},
                "difficulty": "medium",
            },
            id="overlong_question",
        ),
        pytest.param(
            {
                "question": "题目",
                "standard_answer": "答案",
                "grading_rules": [],
                "difficulty": "medium",
            },
            id="grading_rules_not_object",
        ),
        pytest.param(
            {
                "question": "题目",
                "standard_answer": "答案",
                "grading_rules": {},
                "difficulty": "hard",
            },
            id="invalid_difficulty",
        ),
        pytest.param(
            {
                "question": 1,
                "standard_answer": "答案",
                "grading_rules": {},
                "difficulty": "medium",
            },
            id="wrong_type_question",
        ),
        pytest.param(
            {
                "result": "unknown",
                "confidence": 0.5,
                "feedback": "反馈",
                "reason": "",
            },
            id="invalid_result",
        ),
        pytest.param(
            {
                "result": "passed",
                "confidence": 1.5,
                "feedback": "反馈",
                "reason": "",
            },
            id="confidence_out_of_range",
        ),
        pytest.param(
            {
                "result": "passed",
                "confidence": 0.5,
                "feedback": " ",
                "reason": "",
            },
            id="blank_feedback",
        ),
        pytest.param(
            {
                "question": "题目",
                "standard_answer": "答案",
                "grading_rules": {},
                "difficulty": "medium",
                "result": "passed",
                "confidence": 0.5,
                "feedback": "反馈",
                "reason": "",
            },
            id="mixed_structures",
        ),
        pytest.param(
            {"score": 1},
            id="neither_structure",
        ),
        pytest.param("题目", id="output_not_object"),
    ],
)
def test_agent_runtime_event_rejects_invalid_review_output(
    output: object,
):
    """
    结构化输出的字段、类型、长度和枚举必须严格校验。
    """
    with pytest.raises(ValidationError):
        validate_agent_runtime_event(
            {
                "type": "completed",
                "request_id": "request-001",
                "output": output,
            }
        )


# ---------------------------------------------------------------------------
# 任务 8：图片描述符与结构化视觉分析协议。
# ---------------------------------------------------------------------------

IMAGE_ID_ONE = "99999999-9999-4999-8999-999999999999"
IMAGE_ID_TWO = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
IMAGE_ID_THREE = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

# 明显虚构的摘要与地址：黄金夹具不允许出现真实密钥或真实对象地址。
IMAGE_SHA256 = "0123456789abcdef" * 4
IMAGE_FETCH_URL = "https://objects.test/vision/one.png?sig=fixed"
FAR_FUTURE = "2099-01-01T00:00:00+08:00"

# Go 侧 contract_test.go 保存同一份字面量：Go 断言自己恰好编出这些字节，
# Python 断言能原样解析。字段顺序即 Go 结构体顺序。
IMAGE_MAIN_REQUEST_JSON = (
    '{"contract_version":"1.5",'
    '"request_id":"image-main-1",'
    '"run_id":"11111111-1111-4111-8111-111111111111",'
    '"mode":"main",'
    '"memory_search_mode":"off",'
    '"user":{"id":"22222222-2222-4222-8222-222222222222",'
    '"role":"student"},'
    '"conversation":{"id":'
    '"33333333-3333-4333-8333-333333333333",'
    '"subject":"physics","education_stage":"high"},'
    '"message":{"id":'
    '"44444444-4444-4444-8444-444444444444",'
    '"sequence_number":7,"content":"请解释这张图片里的题目。"},'
    '"context_policy":{"before_sequence":7,'
    '"history_turn_limit":10,"memory_enabled":false},'
    '"side_thread_id":null,'
    '"anchor_message_id":null,'
    '"locale":"zh-CN",'
    '"deadline_at":"2026-09-15T20:00:00+08:00",'
    '"images":[{"id":"99999999-9999-4999-8999-999999999999",'
    '"ordinal":1,"mime_type":"image/png","size_bytes":123456,'
    '"width":1600,"height":900,'
    '"sha256":"0123456789abcdef0123456789abcdef'
    '0123456789abcdef0123456789abcdef",'
    '"fetch_url":"https://objects.test/vision/one.png?sig=fixed",'
    '"expires_at":"2099-01-01T00:00:00+08:00"}]}'
)

# 黄金视觉分析的紧凑 JSON：Go 侧用同一份字面量断言字节数一致。
IMAGE_SUFFICIENT_ANALYSIS_JSON = (
    '{"schema_version":"1","status":"sufficient",'
    '"combined_problem_text":"如图，AB 垂直于 CD，求角 x 的度数。",'
    '"images":[{"id":'
    '"99999999-9999-4999-8999-999999999999",'
    '"ordinal":1,"transcribed_text":"题干与图形转写文本",'
    '"observations":['
    '{"text":"题干写明 AB 垂直于 CD",'
    '"evidence_source":"explicit_text","confidence":0.95,'
    '"region":{"image_id":'
    '"99999999-9999-4999-8999-999999999999",'
    '"x":0.25,"y":0.25,"width":0.5,"height":0.5}},'
    '{"text":"图上角 x 处有直角标记",'
    '"evidence_source":"explicit_marker","confidence":0.9},'
    '{"text":"两条线段呈正交布局",'
    '"evidence_source":"visual_layout","confidence":0.8}],'
    '"quality_issues":["blur"]}],'
    '"cross_image_notes":[],"uncertainties":[]}'
)

# 视觉来源事实在线上形状里的固定字节段，字段顺序与 Go 端逐项一致。
# Go 侧 contract_test.go 有同一份字面量：Go 断言自己编出的来源字段
# 逐字节等于它，Python 断言整条事件等于它。
VISION_SOURCE_FIELDS_JSON = (
    '"model_name":"deepseek-flash",'
    '"prompt_version":"vision-v1",'
    '"persistence_schema_version":"vision-schema-v1",'
    '"repaired":false'
)

# Python Runtime 写出的黄金视觉事件，Go 侧用同一份字面量做严格解码。
IMAGE_SUFFICIENT_EVENT_JSON = (
    '{"request_id":"image-main-1",'
    '"type":"vision_analysis",'
    '"analysis":'
    + IMAGE_SUFFICIENT_ANALYSIS_JSON
    + ","
    + VISION_SOURCE_FIELDS_JSON
    + "}"
)

# 复用候选的线上形状：analysis 在前，来源字段在后。
REUSABLE_VISION_CANDIDATE_JSON = (
    '{"analysis":'
    + IMAGE_SUFFICIENT_ANALYSIS_JSON
    + ","
    + VISION_SOURCE_FIELDS_JSON
    + "}"
)

# 黄金视觉分析紧凑 JSON 的字节数：两端各用同一夹具断言同一个数字，
# 证明两侧的大小口径逐字节一致。
IMAGE_SUFFICIENT_ANALYSIS_BYTES = 703


def valid_image_payload(
    ordinal: int = 1,
    image_id: str = IMAGE_ID_ONE,
    **overrides: Any,
) -> dict[str, Any]:
    """
    返回一张合法的内部图片描述符。
    """
    payload: dict[str, Any] = {
        "id": image_id,
        "ordinal": ordinal,
        "mime_type": "image/png",
        "size_bytes": 123456,
        "width": 1600,
        "height": 900,
        "sha256": IMAGE_SHA256,
        "fetch_url": IMAGE_FETCH_URL,
        "expires_at": FAR_FUTURE,
    }
    payload.update(overrides)

    return payload


def valid_image_request_payload(
    count: int = 1,
) -> dict[str, Any]:
    """
    返回一份携带 1～3 张有序图片的主线请求。
    """
    payload = valid_main_request_payload()
    identifiers = [
        IMAGE_ID_ONE,
        IMAGE_ID_TWO,
        IMAGE_ID_THREE,
    ]

    payload["images"] = [
        valid_image_payload(
            ordinal=position,
            image_id=identifiers[position - 1],
        )
        for position in range(1, count + 1)
    ]

    return payload


def valid_observation_payload(
    evidence_source: str = "explicit_text",
    **overrides: Any,
) -> dict[str, Any]:
    payload: dict[str, Any] = {
        "text": "题干写明 AB 垂直于 CD",
        "evidence_source": evidence_source,
        "confidence": 0.9,
    }
    payload.update(overrides)

    return payload


def valid_image_analysis_payload(
    image_id: str = IMAGE_ID_ONE,
    ordinal: int = 1,
    **overrides: Any,
) -> dict[str, Any]:
    payload: dict[str, Any] = {
        "id": image_id,
        "ordinal": ordinal,
        "transcribed_text": "题干与图形转写文本",
        "observations": [valid_observation_payload()],
        "quality_issues": [],
    }
    payload.update(overrides)

    return payload


def valid_analysis_payload(
    status: str = "sufficient",
    **overrides: Any,
) -> dict[str, Any]:
    """
    返回三种状态各自的最小合法结构化视觉分析。
    """
    payload: dict[str, Any] = {
        "schema_version": "1",
        "status": status,
        "images": [valid_image_analysis_payload()],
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
                "image_ids": [IMAGE_ID_ONE],
            }
        ]
    else:
        payload["reupload_reason"] = (
            "图片过于模糊，无法可靠识别题目。"
        )
        payload["uncertainties"] = [
            {
                "description": "题干区域模糊",
                "image_ids": [IMAGE_ID_ONE],
            }
        ]
        payload["images"] = [
            valid_image_analysis_payload(
                transcribed_text="",
                observations=[],
            )
        ]

    payload.update(overrides)

    return payload


def vision_source_payload(
    **overrides: Any,
) -> dict[str, Any]:
    """
    返回一份合法的视觉来源字段。

    字段取值与黄金字面量一致：默认值就是冻结的黄金来源事实，
    需要单独测试某个字段时用 overrides 覆盖。
    """
    payload: dict[str, Any] = {
        "model_name": "deepseek-flash",
        "prompt_version": "vision-v1",
        "persistence_schema_version": "vision-schema-v1",
        "repaired": False,
    }
    payload.update(overrides)

    return payload


def vision_event_payload(
    analysis: dict[str, Any] | None = None,
    request_id: str = "request-001",
    **source_overrides: Any,
) -> dict[str, Any]:
    return {
        "request_id": request_id,
        "type": "vision_analysis",
        "analysis": (
            analysis
            if analysis is not None
            else valid_analysis_payload()
        ),
        **vision_source_payload(**source_overrides),
    }


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("sha256", "z" * 64),
        ("fetch_url", "https://objects.test/secret/key?sig=leak#frag"),
        ("fetch_url", "https://objects.test/secret/key?sig=leak\n"),
    ],
    ids=["digest", "fragment", "control_character"],
)
def test_agent_runtime_error_text_does_not_leak_sensitive_values(
    field: str,
    value: str,
):
    """
    校验错误不得回显带签名的地址或摘要。

    pydantic 默认会把 input_value 渲染进异常文本，本协议在
    请求模型和判别联合适配器两层关闭该回显；这里断言开关
    确实生效，否则非法取值会被原样写进日志。
    """
    payload = valid_image_request_payload()
    payload["images"][0][field] = value

    with pytest.raises(ValidationError) as error:
        AgentRuntimeRequest.model_validate(payload)

    message = str(error.value)

    assert "input_value" not in message
    assert "objects.test" not in message
    assert "sig=leak" not in message
    assert value[:20] not in message
    assert "zzzz" not in message


def test_agent_runtime_event_error_text_does_not_leak_sensitive_values():
    """
    事件错误同样不得回显：视觉事件由判别联合适配器渲染错误，
    需要适配器自身关闭回显才生效。
    """
    payload = vision_event_payload()
    payload["analysis"]["images"][0][
        "fetch_url"
    ] = "https://objects.test/secret/key?sig=leak"

    with pytest.raises(ValidationError) as error:
        validate_agent_runtime_event(payload)

    message = str(error.value)

    assert "input_value" not in message
    assert "objects.test" not in message
    assert "sig=leak" not in message


@pytest.mark.parametrize("count", [1, 2, 3])
def test_agent_runtime_request_accepts_ordered_images(count: int):
    """
    主线接受 1～3 张图片并保持原始顺序。
    """
    request = AgentRuntimeRequest.model_validate(
        valid_image_request_payload(count)
    )

    assert len(request.images) == count

    for position, image in enumerate(
        request.images,
        start=1,
    ):
        assert image.ordinal == position


def test_agent_runtime_request_rejects_too_many_images():
    payload = valid_image_request_payload(count=3)
    payload["images"].append(
        valid_image_payload(
            ordinal=4,
            image_id="cccccccc-cccc-4ccc-8ccc-cccccccccccc",
        )
    )

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "mode",
    ["side", "review_generate", "review_evaluate"],
)
def test_agent_runtime_request_rejects_images_outside_main(
    mode: str,
):
    """
    旁路与复习模式一律禁止携带图片描述符。
    """
    if mode == "side":
        payload = valid_image_request_payload()
        payload["mode"] = "side"
        payload["anchor_message_id"] = (
            "55555555-5555-4555-8555-555555555555"
        )
        payload["side_thread_id"] = (
            "66666666-6666-4666-8666-666666666666"
        )
        payload["context_policy"]["history_turn_limit"] = 3
    else:
        payload = valid_review_request_payload(mode)
        payload["images"] = [valid_image_payload()]

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "identifier",
    [
        "not-a-uuid",
        "99999999-9999-4999-8999-99999999999",
        "99999999-9999-4999-8999-9999999999999",
        "99999999999949998999999999999999",
        "urn:uuid:99999999-9999-4999-8999-999999999999",
        "{99999999-9999-4999-8999-999999999999}",
        "99999999-9999-4999-8999-99999999999z",
        "99999999-9999-4999-8999-99999999999A",
        "99999999-9999-4999-8999-99999999999G",
        "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa".upper(),
    ],
    ids=[
        "not_a_uuid",
        "too_short",
        "too_long",
        "no_hyphen",
        "urn_form",
        "braced_form",
        "non_hex",
        "uppercase_suffix",
        "uppercase_hex",
        "uppercase_all",
    ],
)
def test_agent_runtime_request_rejects_non_canonical_image_ids(
    identifier: str,
):
    """
    图片编号必须是规范小写 UUID 文本，不接受 URN、花括号、
    无连字符或大写形式。
    """
    payload = valid_image_request_payload()
    payload["images"][0]["id"] = identifier

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_request_rejects_duplicate_image_ids():
    """
    同一 UUID 用大写形式重复，也必须被拒绝。
    """
    payload = valid_image_request_payload(count=2)
    payload["images"][1]["id"] = (
        payload["images"][0]["id"].upper()
    )

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)

    payload = valid_image_request_payload(count=2)
    payload["images"][1]["id"] = payload["images"][0]["id"]

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    ("position", "ordinal"),
    [
        (0, 0),
        (0, -1),
        (0, 2),
        (1, 1),
        (2, 2),
    ],
    ids=[
        "zero_ordinal",
        "negative_ordinal",
        "skipped_ordinal",
        "repeated_ordinal",
        "out_of_order",
    ],
)
def test_agent_runtime_request_rejects_invalid_ordinals(
    position: int,
    ordinal: int,
):
    payload = valid_image_request_payload(count=3)
    payload["images"][position]["ordinal"] = ordinal

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "mime_type",
    ["image/jpeg", "image/png", "image/webp"],
)
def test_agent_runtime_request_accepts_known_mime_types(
    mime_type: str,
):
    payload = valid_image_request_payload()
    payload["images"][0]["mime_type"] = mime_type

    request = AgentRuntimeRequest.model_validate(payload)

    assert request.images[0].mime_type == mime_type


@pytest.mark.parametrize(
    "mime_type",
    ["image/gif", "image/png+json", "application/octet-stream", ""],
)
def test_agent_runtime_request_rejects_unknown_mime_types(
    mime_type: str,
):
    payload = valid_image_request_payload()
    payload["images"][0]["mime_type"] = mime_type

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "size_bytes",
    [1, MAX_RUNTIME_IMAGE_SIZE_BYTES],
)
def test_agent_runtime_request_accepts_size_boundaries(
    size_bytes: int,
):
    payload = valid_image_request_payload()
    payload["images"][0]["size_bytes"] = size_bytes

    request = AgentRuntimeRequest.model_validate(payload)

    assert request.images[0].size_bytes == size_bytes


@pytest.mark.parametrize(
    "size_bytes",
    [0, -1, MAX_RUNTIME_IMAGE_SIZE_BYTES + 1],
)
def test_agent_runtime_request_rejects_invalid_sizes(
    size_bytes: int,
):
    payload = valid_image_request_payload()
    payload["images"][0]["size_bytes"] = size_bytes

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_request_accepts_total_size_boundary():
    """
    三张图的总大小恰好等于上限时仍然接受。
    """
    per_image = MAX_RUNTIME_IMAGES_TOTAL_SIZE_BYTES // 3
    payload = valid_image_request_payload(count=3)

    for image in payload["images"]:
        image["size_bytes"] = per_image

    payload["images"][0]["size_bytes"] = (
        MAX_RUNTIME_IMAGES_TOTAL_SIZE_BYTES - 2 * per_image
    )

    request = AgentRuntimeRequest.model_validate(payload)

    assert sum(
        image.size_bytes for image in request.images
    ) == MAX_RUNTIME_IMAGES_TOTAL_SIZE_BYTES


def test_agent_runtime_request_rejects_oversized_total():
    payload = valid_image_request_payload(count=2)
    payload["images"][0]["size_bytes"] = (
        MAX_RUNTIME_IMAGE_SIZE_BYTES
    )
    payload["images"][1]["size_bytes"] = (
        MAX_RUNTIME_IMAGES_TOTAL_SIZE_BYTES
        - MAX_RUNTIME_IMAGE_SIZE_BYTES
        + 1
    )

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    ("width", "height"),
    [
        (1, 1),
        (MAX_RUNTIME_IMAGE_DIMENSION, 1),
        (1, MAX_RUNTIME_IMAGE_DIMENSION),
        (4000, 4000),
    ],
)
def test_agent_runtime_request_accepts_dimension_boundaries(
    width: int,
    height: int,
):
    payload = valid_image_request_payload()
    payload["images"][0]["width"] = width
    payload["images"][0]["height"] = height

    request = AgentRuntimeRequest.model_validate(payload)

    assert request.images[0].width == width
    assert request.images[0].height == height


@pytest.mark.parametrize(
    ("width", "height"),
    [
        (0, 100),
        (100, 0),
        (-1, 100),
        (MAX_RUNTIME_IMAGE_DIMENSION + 1, 1),
        (1, MAX_RUNTIME_IMAGE_DIMENSION + 1),
        (4096, 4096),
    ],
    ids=[
        "zero_width",
        "zero_height",
        "negative_width",
        "width_too_large",
        "height_too_large",
        "pixels_too_large",
    ],
)
def test_agent_runtime_request_rejects_invalid_dimensions(
    width: int,
    height: int,
):
    payload = valid_image_request_payload()
    payload["images"][0]["width"] = width
    payload["images"][0]["height"] = height

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "digest",
    [
        "0123456789abcdef" * 3,
        "0123456789abcdef" * 4 + "0",
        "0123456789abcdef" * 4 + "f",
        "0123456789ABCDEF" * 4,
        "z" * 64,
        "sha256:0123456789abcdef" + "0" * 47,
        "",
    ],
    ids=[
        "too_short",
        "too_long",
        "uppercase_suffix",
        "uppercase",
        "non_hex",
        "prefixed",
        "empty",
    ],
)
def test_agent_runtime_request_rejects_invalid_digests(
    digest: str,
):
    payload = valid_image_request_payload()
    payload["images"][0]["sha256"] = digest

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "url",
    [
        "objects.test/vision/one.png",
        "ftp://objects.test/vision/one.png",
        "https://",
        "https:///vision/one.png",
        "https://user:pass@objects.test/vision/one.png",
        "https://objects.test/vision/one.png#fragment",
        "https://objects.test/vis ion/one.png",
        "https://objects.test/vision/one.png\n",
        "",
        "https://objects.test/" + "a" * 4096,
    ],
    ids=[
        "missing_scheme",
        "not_http",
        "missing_host",
        "empty_host",
        "userinfo",
        "fragment",
        "whitespace",
        "control_character",
        "empty",
        "too_long",
    ],
)
def test_agent_runtime_request_rejects_invalid_fetch_urls(
    url: str,
):
    payload = valid_image_request_payload()
    payload["images"][0]["fetch_url"] = url

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "url",
    [
        "https://objects.test/vision/one.png?sig=fixed",
        "http://objects.test/vision/one.png?X-Signature=fixed",
        "https://objects.test:8443/vision/one.png?sig=fixed",
        "https://objects.test",
    ],
)
def test_agent_runtime_request_accepts_signed_fetch_urls(
    url: str,
):
    """
    允许签名 query，也允许不带路径的主机地址。
    """
    payload = valid_image_request_payload()
    payload["images"][0]["fetch_url"] = url

    request = AgentRuntimeRequest.model_validate(payload)

    assert request.images[0].fetch_url == url


@pytest.mark.parametrize(
    "expires_at",
    [
        "2099-01-01T00:00:00+08:00",
        "2099-01-01T00:00:00Z",
    ],
)
def test_agent_runtime_request_accepts_future_expiry(
    expires_at: str,
):
    payload = valid_image_request_payload()
    payload["images"][0]["expires_at"] = expires_at

    request = AgentRuntimeRequest.model_validate(payload)

    assert request.images[0].expires_at.tzinfo is not None


@pytest.mark.parametrize(
    "expires_at",
    [
        "2000-01-01T00:00:00+08:00",
        "2099-01-01T00:00:00",
    ],
    ids=["already_expired", "naive"],
)
def test_agent_runtime_request_rejects_invalid_expiry(
    expires_at: str,
):
    payload = valid_image_request_payload()
    payload["images"][0]["expires_at"] = expires_at

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_request_rejects_unknown_image_field():
    payload = valid_image_request_payload()
    payload["images"][0]["object_key"] = "private/key.png"

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_request_validation_does_not_mutate_input():
    """
    校验不得改写调用方传入的载荷。
    """
    payload = valid_image_request_payload(count=2)
    snapshot = json.loads(json.dumps(payload))

    AgentRuntimeRequest.model_validate(payload)

    assert payload == snapshot

    request = AgentRuntimeRequest.model_validate(payload)

    with pytest.raises(ValidationError):
        request.images[0].id = IMAGE_ID_TWO  # type: ignore[misc]

    assert request.images[0].id == IMAGE_ID_ONE


def test_agent_runtime_plain_request_omits_images():
    """
    纯文字请求序列化后不出现 images 字段。
    """
    request = AgentRuntimeRequest.model_validate(
        valid_main_request_payload()
    )

    assert request.images == ()
    assert "images" not in request.model_dump()
    assert "images" not in request.model_dump_json()


def test_agent_runtime_image_request_keeps_images():
    request = AgentRuntimeRequest.model_validate(
        valid_image_request_payload()
    )

    assert "images" in request.model_dump_json()


def test_agent_runtime_image_main_request_golden_json():
    """
    Go 写出的黄金带图请求必须能被原样解析。
    同一份字面量也保存在 Go 侧 contract_test.go。
    """
    request = AgentRuntimeRequest.model_validate_json(
        IMAGE_MAIN_REQUEST_JSON
    )

    assert request.contract_version == "1.5"
    assert request.mode == "main"
    assert request.memory_search_mode == "off"
    assert len(request.images) == 1

    image = request.images[0]

    assert image.id == IMAGE_ID_ONE
    assert image.ordinal == 1
    assert image.mime_type == "image/png"
    assert image.size_bytes == 123456
    assert image.width == 1600
    assert image.height == 900
    assert image.sha256 == IMAGE_SHA256
    assert image.fetch_url == IMAGE_FETCH_URL
    assert image.expires_at.tzinfo is not None


@pytest.mark.parametrize(
    "status",
    ["sufficient", "needs_clarification", "needs_reupload"],
)
def test_agent_runtime_vision_analysis_accepts_three_statuses(
    status: str,
):
    analysis = AgentRuntimeVisionAnalysis.model_validate(
        valid_analysis_payload(status)
    )

    assert analysis.status == status


@pytest.mark.parametrize(
    ("path", "invalid_value"),
    [
        (("status",), "unclear"),
        (("schema_version",), "2"),
        (("images", 0, "observations", 0, "evidence_source"), "guess"),
        (("images", 0, "quality_issues"), ["blurry"]),
    ],
    ids=[
        "unknown_status",
        "unknown_schema_version",
        "unknown_evidence_source",
        "unknown_quality_issue",
    ],
)
def test_agent_runtime_vision_analysis_rejects_unknown_enums(
    path: tuple[Any, ...],
    invalid_value: Any,
):
    payload = valid_analysis_payload()

    target: Any = payload

    for key in path[:-1]:
        target = target[key]

    target[path[-1]] = invalid_value

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


@pytest.mark.parametrize(
    ("status", "mutate"),
    [
        pytest.param(
            "sufficient",
            lambda payload: payload.pop(
                "combined_problem_text"
            ),
            id="sufficient_without_problem_text",
        ),
        pytest.param(
            "sufficient",
            lambda payload: payload.update(
                {"clarification_question": "请确认角 x 的位置。"}
            ),
            id="sufficient_with_clarification",
        ),
        pytest.param(
            "sufficient",
            lambda payload: payload.update(
                {"reupload_reason": "图片模糊"}
            ),
            id="sufficient_with_reupload_reason",
        ),
        pytest.param(
            "sufficient",
            lambda payload: payload.update(
                {"raw_model_response": "hidden"}
            ),
            id="sufficient_with_unknown_field",
        ),
        pytest.param(
            "needs_clarification",
            lambda payload: payload.pop(
                "clarification_question"
            ),
            id="clarification_without_question",
        ),
        pytest.param(
            "needs_clarification",
            lambda payload: payload.update(
                {"uncertainties": []}
            ),
            id="clarification_without_uncertainty",
        ),
        pytest.param(
            "needs_clarification",
            lambda payload: payload.pop(
                "combined_problem_text"
            ),
            id="clarification_without_problem_text",
        ),
        pytest.param(
            "needs_clarification",
            lambda payload: payload.update(
                {"reupload_reason": "图片模糊"}
            ),
            id="clarification_with_reupload_reason",
        ),
        pytest.param(
            "needs_reupload",
            lambda payload: payload.pop(
                "reupload_reason"
            ),
            id="reupload_without_reason",
        ),
        pytest.param(
            "needs_reupload",
            lambda payload: payload.update(
                {"combined_problem_text": "求角 x。"}
            ),
            id="reupload_with_problem_text",
        ),
        pytest.param(
            "needs_reupload",
            lambda payload: payload.update(
                {"uncertainties": []}
            ),
            id="reupload_without_uncertainty",
        ),
        pytest.param(
            "needs_reupload",
            lambda payload: payload.update(
                {
                    "cross_image_notes": [
                        {
                            "text": "第二张是第一张的放大",
                            "image_ids": [IMAGE_ID_ONE],
                            "evidence_source": "explicit_text",
                            "confidence": 0.9,
                        }
                    ]
                }
            ),
            id="reupload_with_cross_image_notes",
        ),
        pytest.param(
            "needs_reupload",
            lambda payload: payload["images"][0].update(
                {"transcribed_text": "题干文本"}
            ),
            id="reupload_with_transcribed_text",
        ),
        pytest.param(
            "needs_reupload",
            lambda payload: payload["images"][0].update(
                {
                    "observations": [
                        valid_observation_payload()
                    ]
                }
            ),
            id="reupload_with_observations",
        ),
        pytest.param(
            "needs_reupload",
            lambda payload: payload.update(
                {"clarification_question": "请确认角 x 的位置。"}
            ),
            id="reupload_with_clarification",
        ),
    ],
)
def test_agent_runtime_vision_analysis_rejects_status_matrix_violations(
    status: str,
    mutate,
):
    """
    三种状态的必填与禁止字段必须严格生效。
    """
    payload = valid_analysis_payload(status)
    mutate(payload)

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_sufficient_allows_uncertainty():
    """
    矩阵规定 `sufficient` 的 uncertainties 可空，而非必须为空。
    """
    payload = valid_analysis_payload("sufficient")
    payload["uncertainties"] = [
        {
            "description": "角标末位有点糊",
            "image_ids": [IMAGE_ID_ONE],
        }
    ]

    analysis = AgentRuntimeVisionAnalysis.model_validate(
        payload
    )

    assert len(analysis.uncertainties) == 1


def test_agent_runtime_vision_analysis_orders_images():
    """
    分析里的图片必须与请求一样保持 1..n 的顺序。
    """
    payload = valid_analysis_payload()
    payload["images"] = [
        valid_image_analysis_payload(
            image_id=IMAGE_ID_TWO,
            ordinal=1,
        ),
        valid_image_analysis_payload(
            image_id=IMAGE_ID_ONE,
            ordinal=2,
        ),
    ]

    analysis = AgentRuntimeVisionAnalysis.model_validate(
        payload
    )

    assert [
        image.ordinal for image in analysis.images
    ] == [1, 2]

    payload["images"] = [
        valid_image_analysis_payload(
            image_id=IMAGE_ID_ONE,
            ordinal=2,
        ),
        valid_image_analysis_payload(
            image_id=IMAGE_ID_TWO,
            ordinal=1,
        ),
    ]

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


@pytest.mark.parametrize(
    "mutate",
    [
        pytest.param(
            lambda payload: payload.update({"images": []}),
            id="empty_images",
        ),
        pytest.param(
            lambda payload: payload["images"].append(
                valid_image_analysis_payload(
                    image_id=IMAGE_ID_TWO,
                    ordinal=3,
                )
            ),
            id="ordinal_gap",
        ),
        pytest.param(
            lambda payload: payload["images"][0].update(
                {"ordinal": 2}
            ),
            id="ordinal_mismatch",
        ),
    ],
)
def test_agent_runtime_vision_analysis_rejects_invalid_image_lists(
    mutate,
):
    """
    单图分析里的编号与 ordinal 必须自洽；"分析图不在请求里"
    这一类需要请求上下文，放在请求级校验里覆盖。
    """
    payload = valid_analysis_payload()
    mutate(payload)

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_rejects_duplicate_image_ids():
    payload = valid_analysis_payload()
    payload["images"] = [
        valid_image_analysis_payload(),
        valid_image_analysis_payload(ordinal=2),
    ]

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_limits_observations():
    payload = valid_analysis_payload()
    payload["images"][0]["observations"] = [
        valid_observation_payload()
        for _ in range(
            MAX_VISION_OBSERVATIONS_PER_IMAGE
        )
    ]

    AgentRuntimeVisionAnalysis.model_validate(payload)

    payload["images"][0]["observations"].append(
        valid_observation_payload()
    )

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_limits_quality_issues():
    payload = valid_analysis_payload()
    payload["images"][0]["quality_issues"] = [
        "blur",
        "cropped",
        "occluded",
        "glare",
        "rotated",
        "low_contrast",
        "incomplete_page",
        "other",
    ]

    AgentRuntimeVisionAnalysis.model_validate(payload)

    payload["images"][0]["quality_issues"] = [
        "blur"
    ] * (MAX_VISION_QUALITY_ISSUES_PER_IMAGE + 1)

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )

    payload["images"][0]["quality_issues"] = [
        "blur",
        "blur",
    ]

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_limits_transcribed_text():
    payload = valid_analysis_payload()
    payload["images"][0]["transcribed_text"] = (
        "题" * MAX_VISION_TRANSCRIBED_TEXT_LENGTH
    )

    AgentRuntimeVisionAnalysis.model_validate(payload)

    payload["images"][0]["transcribed_text"] = (
        "题" * (MAX_VISION_TRANSCRIBED_TEXT_LENGTH + 1)
    )

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )

    payload["images"][0]["transcribed_text"] = "   "

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_limits_problem_text():
    payload = valid_analysis_payload()
    payload["combined_problem_text"] = (
        "题" * MAX_VISION_COMBINED_PROBLEM_TEXT_LENGTH
    )

    AgentRuntimeVisionAnalysis.model_validate(payload)

    payload["combined_problem_text"] = (
        "题"
        * (MAX_VISION_COMBINED_PROBLEM_TEXT_LENGTH + 1)
    )

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )

    payload["combined_problem_text"] = "   "

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_limits_clarification_question():
    payload = valid_analysis_payload("needs_clarification")
    payload["clarification_question"] = (
        "问" * MAX_VISION_CLARIFICATION_QUESTION_LENGTH
    )

    AgentRuntimeVisionAnalysis.model_validate(payload)

    payload["clarification_question"] = (
        "问"
        * (MAX_VISION_CLARIFICATION_QUESTION_LENGTH + 1)
    )

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_limits_reupload_reason():
    payload = valid_analysis_payload("needs_reupload")
    payload["reupload_reason"] = (
        "因" * MAX_VISION_REUPLOAD_REASON_LENGTH
    )

    AgentRuntimeVisionAnalysis.model_validate(payload)

    payload["reupload_reason"] = (
        "因" * (MAX_VISION_REUPLOAD_REASON_LENGTH + 1)
    )

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_limits_item_text():
    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0]["text"] = (
        "观" * MAX_VISION_ITEM_TEXT_LENGTH
    )

    AgentRuntimeVisionAnalysis.model_validate(payload)

    payload["images"][0]["observations"][0]["text"] = (
        "观" * (MAX_VISION_ITEM_TEXT_LENGTH + 1)
    )

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )

    payload["images"][0]["observations"][0]["text"] = "  "

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


@pytest.mark.parametrize(
    "confidence",
    [0, 1, 0.5],
)
def test_agent_runtime_vision_analysis_accepts_confidence_bounds(
    confidence: float,
):
    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0][
        "confidence"
    ] = confidence

    AgentRuntimeVisionAnalysis.model_validate(payload)


@pytest.mark.parametrize(
    "confidence",
    [-0.1, 1.1, 2],
)
def test_agent_runtime_vision_analysis_rejects_confidence_out_of_range(
    confidence: float,
):
    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0][
        "confidence"
    ] = confidence

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_rejects_non_finite_numbers():
    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0][
        "confidence"
    ] = float("nan")

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )

    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0]["region"] = {
        "image_id": IMAGE_ID_ONE,
        "x": float("inf"),
        "y": 0.25,
        "width": 0.5,
        "height": 0.5,
    }

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


@pytest.mark.parametrize(
    ("x", "y", "width", "height"),
    [
        (0, 0, 1, 1),
        (0, 0, 0.5, 0.5),
        (0.5, 0.5, 0.5, 0.5),
        (0.9, 0.1, 0.1, 0.9),
    ],
)
def test_agent_runtime_vision_analysis_accepts_region_boundaries(
    x: float,
    y: float,
    width: float,
    height: float,
):
    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0]["region"] = {
        "image_id": IMAGE_ID_ONE,
        "x": x,
        "y": y,
        "width": width,
        "height": height,
    }

    AgentRuntimeVisionAnalysis.model_validate(payload)


@pytest.mark.parametrize(
    ("x", "y", "width", "height"),
    [
        (-0.1, 0, 0.5, 0.5),
        (0, -0.1, 0.5, 0.5),
        (1.1, 0, 0.5, 0.5),
        (0, 1.1, 0.5, 0.5),
        (0.5, 0.5, -0.1, 0.5),
        (0.5, 0.5, 0, 0.5),
        (0.5, 0.5, 0.6, 0.5),
        (0.5, 0.5, 0.5, 0.6),
        (0.75, 0.25, 0.5, 0.5),
    ],
    ids=[
        "x_below_zero",
        "y_below_zero",
        "x_above_one",
        "y_above_one",
        "negative_width",
        "zero_area",
        "overflow_width",
        "overflow_height",
        "overflow_both",
    ],
)
def test_agent_runtime_vision_analysis_rejects_invalid_regions(
    x: float,
    y: float,
    width: float,
    height: float,
):
    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0]["region"] = {
        "image_id": IMAGE_ID_ONE,
        "x": x,
        "y": y,
        "width": width,
        "height": height,
    }

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_rejects_region_of_other_image():
    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0]["region"] = {
        "image_id": IMAGE_ID_TWO,
        "x": 0.1,
        "y": 0.1,
        "width": 0.5,
        "height": 0.5,
    }

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_accepts_cross_image_notes():
    payload = valid_analysis_payload()
    payload["images"] = [
        valid_image_analysis_payload(),
        valid_image_analysis_payload(
            image_id=IMAGE_ID_TWO,
            ordinal=2,
        ),
    ]
    payload["cross_image_notes"] = [
        {
            "text": "第二张图是第一张图右侧区域的放大",
            "image_ids": [IMAGE_ID_ONE, IMAGE_ID_TWO],
            "evidence_source": "explicit_text",
            "confidence": 0.9,
        }
    ]

    analysis = AgentRuntimeVisionAnalysis.model_validate(
        payload
    )

    assert len(analysis.cross_image_notes) == 1
    assert analysis.cross_image_notes[0].image_ids == (
        IMAGE_ID_ONE,
        IMAGE_ID_TWO,
    )


@pytest.mark.parametrize(
    "image_ids",
    [
        [IMAGE_ID_ONE],
        [IMAGE_ID_ONE, IMAGE_ID_ONE],
        [
            IMAGE_ID_ONE,
            "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
        ],
        [
            IMAGE_ID_ONE,
            IMAGE_ID_TWO,
            IMAGE_ID_THREE,
            "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
        ],
    ],
    ids=[
        "single_id",
        "duplicate_ids",
        "unknown_id",
        "too_many_ids",
    ],
)
def test_agent_runtime_vision_analysis_rejects_invalid_cross_image_notes(
    image_ids: list[str],
):
    payload = valid_analysis_payload()
    payload["images"] = [
        valid_image_analysis_payload(),
        valid_image_analysis_payload(
            image_id=IMAGE_ID_TWO,
            ordinal=2,
        ),
        valid_image_analysis_payload(
            image_id=IMAGE_ID_THREE,
            ordinal=3,
        ),
    ]
    payload["cross_image_notes"] = [
        {
            "text": "跨图说明",
            "image_ids": image_ids,
            "evidence_source": "visual_layout",
            "confidence": 0.5,
        }
    ]

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_accepts_uncertainties():
    payload = valid_analysis_payload()
    payload["uncertainties"] = [
        {
            "description": "角标可能是 30°，但末位模糊",
            "image_ids": [IMAGE_ID_ONE],
            "region": {
                "image_id": IMAGE_ID_ONE,
                "x": 0.1,
                "y": 0.1,
                "width": 0.2,
                "height": 0.2,
            },
        }
    ]

    analysis = AgentRuntimeVisionAnalysis.model_validate(
        payload
    )

    assert len(analysis.uncertainties) == 1


@pytest.mark.parametrize(
    "mutate",
    [
        pytest.param(
            lambda payload: payload.update({"image_ids": []}),
            id="empty_image_ids",
        ),
        pytest.param(
            lambda payload: payload.update(
                {
                    "image_ids": [
                        IMAGE_ID_ONE,
                        IMAGE_ID_ONE,
                    ]
                }
            ),
            id="duplicate_image_ids",
        ),
        pytest.param(
            lambda payload: payload.update(
                {"image_ids": [IMAGE_ID_TWO]}
            ),
            id="unknown_image_id",
        ),
        pytest.param(
            lambda payload: payload.update(
                {
                    "region": {
                        "image_id": IMAGE_ID_TWO,
                        "x": 0.1,
                        "y": 0.1,
                        "width": 0.2,
                        "height": 0.2,
                    }
                }
            ),
            id="region_not_in_image_ids",
        ),
    ],
)
def test_agent_runtime_vision_analysis_rejects_invalid_uncertainties(
    mutate,
):
    payload = valid_analysis_payload()
    uncertainty = {
        "description": "角标可能模糊",
        "image_ids": [IMAGE_ID_ONE],
    }
    mutate(uncertainty)
    payload["uncertainties"] = [uncertainty]

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_rejects_unknown_field():
    payload = valid_analysis_payload()
    payload["raw_model_response"] = "hidden"

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )

    payload = valid_analysis_payload()
    payload["images"][0]["observations"][0][
        "raw_bbox"
    ] = [1, 2, 3, 4]

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_rejects_sensitive_fields():
    """
    分析结构不得携带地址、摘要、Base64 或对象键字段。
    """
    for forbidden in (
        "fetch_url",
        "sha256",
        "image_base64",
        "object_key",
        "reasoning",
    ):
        payload = valid_analysis_payload()
        payload[forbidden] = "x"

        with pytest.raises(ValidationError):
            AgentRuntimeVisionAnalysis.model_validate(
                payload
            )


def compact_analysis_size(
    analysis: AgentRuntimeVisionAnalysis,
) -> int:
    """
    与协议实现同口径：紧凑 JSON 的 UTF-8 字节数。
    """
    return len(
        json.dumps(
            analysis.model_dump(),
            separators=(",", ":"),
            ensure_ascii=False,
        ).encode("utf-8")
    )


def analysis_with_observation_text(
    total: int,
) -> dict[str, Any]:
    """
    把 total 个 ASCII 字符均匀放进 64 条观察文本里。

    单条文本上限 2000 字符，观察条数上限 64 条，因此这条
    通道最多承载 128000 个字符，足够把分析推到 64 KiB。
    """
    per_item, remainder = divmod(
        total,
        MAX_VISION_OBSERVATIONS_PER_IMAGE,
    )

    assert per_item >= 1
    assert per_item + 1 <= MAX_VISION_ITEM_TEXT_LENGTH

    payload = valid_analysis_payload()
    payload["images"][0]["observations"] = [
        valid_observation_payload(
            text="a" * (per_item + (1 if index < remainder else 0))
        )
        for index in range(
            MAX_VISION_OBSERVATIONS_PER_IMAGE
        )
    ]

    return payload


def test_agent_runtime_vision_analysis_compact_size_boundary():
    """
    紧凑 JSON 恰好等于上限时接受，超过 1 字节即拒绝。

    观察文本是 ASCII，长度每加 1 字节数就加 1，所以先用
    "每条 1 个字符"量出基准，再按差值把总长补到上限。
    """
    baseline = AgentRuntimeVisionAnalysis.model_validate(
        analysis_with_observation_text(
            MAX_VISION_OBSERVATIONS_PER_IMAGE
        )
    )
    baseline_size = compact_analysis_size(baseline)

    target = (
        MAX_VISION_ANALYSIS_BYTES
        - baseline_size
        + MAX_VISION_OBSERVATIONS_PER_IMAGE
    )

    accepted = AgentRuntimeVisionAnalysis.model_validate(
        analysis_with_observation_text(target)
    )

    assert (
        compact_analysis_size(accepted)
        == MAX_VISION_ANALYSIS_BYTES
    )

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            analysis_with_observation_text(target + 1)
        )


def test_agent_runtime_vision_analysis_counts_multibyte_text():
    """
    大小按 UTF-8 字节数计算，不是字符数。

    把一条观察的结尾换成三字节汉字：字符数不变，字节数
    多 2，于是"恰好等于上限"的分析立刻越界。
    """
    baseline = AgentRuntimeVisionAnalysis.model_validate(
        analysis_with_observation_text(
            MAX_VISION_OBSERVATIONS_PER_IMAGE
        )
    )
    target = (
        MAX_VISION_ANALYSIS_BYTES
        - compact_analysis_size(baseline)
        + MAX_VISION_OBSERVATIONS_PER_IMAGE
    )

    payload = analysis_with_observation_text(target)
    first = payload["images"][0]["observations"][0][
        "text"
    ]

    assert (
        compact_analysis_size(
            AgentRuntimeVisionAnalysis.model_validate(
                payload
            )
        )
        == MAX_VISION_ANALYSIS_BYTES
    )

    payload["images"][0]["observations"][0]["text"] = (
        "题" + first[1:]
    )

    with pytest.raises(ValidationError):
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )


def test_agent_runtime_vision_analysis_error_does_not_leak_sensitive_values():
    payload = valid_analysis_payload()
    payload["unexpected_url"] = (
        "https://objects.test/secret/key?sig=leak"
    )

    with pytest.raises(ValidationError) as error:
        AgentRuntimeVisionAnalysis.model_validate(
            payload
        )

    message = str(error.value)

    assert "objects.test" not in message
    assert "leak" not in message


def test_agent_runtime_vision_sufficient_golden_json():
    """
    Python 写出的黄金视觉事件必须与字面量逐字节一致，
    同一份字面量在 Go 侧用于严格解码。
    """
    event = validate_agent_runtime_event(
        json.loads(IMAGE_SUFFICIENT_EVENT_JSON)
    )

    assert (
        agent_runtime_event_adapter.dump_json(
            event
        ).decode("utf-8")
        == IMAGE_SUFFICIENT_EVENT_JSON
    )


def test_agent_runtime_vision_analysis_compact_bytes_match_go():
    """
    黄金视觉分析的紧凑 JSON 字节数与 Go 侧断言同一个数字。
    """
    event = validate_agent_runtime_event(
        json.loads(IMAGE_SUFFICIENT_EVENT_JSON)
    )

    compact = json.dumps(
        event.analysis.model_dump(),
        separators=(",", ":"),
        ensure_ascii=False,
    )

    assert (
        len(compact.encode("utf-8"))
        == IMAGE_SUFFICIENT_ANALYSIS_BYTES
    )


@pytest.mark.parametrize(
    "mode",
    ["side", "review_generate", "review_evaluate"],
)
def test_agent_runtime_vision_event_rejected_outside_main(
    mode: str,
):
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_mode(
            vision_event_payload(),
            mode,
        )


@pytest.mark.parametrize(
    "mode",
    ["side", "review_generate", "review_evaluate"],
)
def test_agent_runtime_analyzing_images_progress_rejected_outside_main(
    mode: str,
):
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_mode(
            {
                "type": "progress",
                "request_id": "request-001",
                "stage": "analyzing_images",
            },
            mode,
        )


def test_agent_runtime_analyzing_images_progress_requires_images():
    """
    纯文字主线不得发送 analyzing_images 进度。
    """
    payload = {
        "type": "progress",
        "request_id": "request-001",
        "stage": "analyzing_images",
    }

    plain = AgentRuntimeRequest.model_validate(
        valid_main_request_payload()
    )

    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            payload,
            plain,
        )

    with_images = AgentRuntimeRequest.model_validate(
        valid_image_request_payload()
    )

    event = validate_agent_runtime_event_for_request(
        payload,
        with_images,
    )

    assert isinstance(
        event,
        AgentRuntimeProgressEvent,
    )
    assert event.stage == "analyzing_images"


def test_agent_runtime_vision_event_requires_images():
    """
    vision_analysis 只接受带图主线请求。
    """
    plain = AgentRuntimeRequest.model_validate(
        valid_main_request_payload()
    )

    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            vision_event_payload(),
            plain,
        )


def test_agent_runtime_vision_event_accepts_matching_request():
    request = AgentRuntimeRequest.model_validate(
        valid_image_request_payload()
    )
    payload = vision_event_payload(
        request_id=request.request_id
    )

    event = validate_agent_runtime_event_for_request(
        payload,
        request,
    )

    assert isinstance(
        event,
        AgentRuntimeVisionAnalysisEvent,
    )


def test_agent_runtime_vision_event_rejects_other_request_id():
    request = AgentRuntimeRequest.model_validate(
        valid_image_request_payload()
    )

    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            vision_event_payload(request_id="other-request"),
            request,
        )


@pytest.mark.parametrize(
    "mutate",
    [
        pytest.param(
            lambda analysis: analysis.update(
                {"images": []}
            ),
            id="missing_image",
        ),
        pytest.param(
            lambda analysis: analysis["images"].append(
                valid_image_analysis_payload(
                    image_id=IMAGE_ID_TWO,
                    ordinal=2,
                )
            ),
            id="extra_image",
        ),
        pytest.param(
            lambda analysis: analysis["images"][0].update(
                {"id": IMAGE_ID_TWO}
            ),
            id="swapped_image",
        ),
        pytest.param(
            lambda analysis: analysis["images"][0].update(
                {"ordinal": 3}
            ),
            id="shifted_ordinal",
        ),
    ],
)
def test_agent_runtime_vision_event_rejects_image_drift(
    mutate,
):
    """
    分析结果与请求图片必须逐项一致；换图、换序或 ordinal
    漂移都必须被拒绝。
    """
    request = AgentRuntimeRequest.model_validate(
        valid_image_request_payload()
    )
    analysis = valid_analysis_payload()
    mutate(analysis)

    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            vision_event_payload(
                analysis=analysis,
                request_id=request.request_id,
            ),
            request,
        )


def test_agent_runtime_vision_event_rejects_reordered_images():
    request = AgentRuntimeRequest.model_validate(
        valid_image_request_payload(count=2)
    )
    analysis = valid_analysis_payload()
    analysis["images"] = [
        valid_image_analysis_payload(
            image_id=IMAGE_ID_TWO,
            ordinal=1,
        ),
        valid_image_analysis_payload(
            image_id=IMAGE_ID_ONE,
            ordinal=2,
        ),
    ]

    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            vision_event_payload(
                analysis=analysis,
                request_id=request.request_id,
            ),
            request,
        )


@pytest.mark.parametrize(
    "extra",
    [
        {"content": "回答片段"},
        {"code": "model_error"},
        {"message": "错误"},
        {"stage": "planning"},
        {"retryable": True},
        {"output": valid_generation_output_payload()},
    ],
    ids=[
        "content",
        "code",
        "message",
        "stage",
        "retryable",
        "output",
    ],
)
def test_agent_runtime_vision_event_rejects_foreign_fields(
    extra: dict[str, Any],
):
    """
    视觉事件不能混入其他事件变体的字段。
    """
    payload = vision_event_payload()
    payload.update(extra)

    with pytest.raises(ValidationError):
        validate_agent_runtime_event(payload)


def test_agent_runtime_vision_event_rejects_unknown_field():
    payload = vision_event_payload()
    payload["unexpected"] = True

    with pytest.raises(ValidationError):
        validate_agent_runtime_event(payload)


@pytest.mark.parametrize(
    "payload",
    [
        {
            "type": "delta",
            "request_id": "request-001",
            "content": "片段",
            "analysis": valid_analysis_payload(),
        },
        {
            "type": "completed",
            "request_id": "request-001",
            "analysis": valid_analysis_payload(),
        },
        {
            "type": "heartbeat",
            "request_id": "request-001",
            "analysis": valid_analysis_payload(),
        },
    ],
)
def test_agent_runtime_non_vision_event_rejects_analysis(
    payload: dict[str, Any],
):
    """
    非视觉事件混入 analysis 必须被拒绝。
    """
    with pytest.raises(ValidationError):
        validate_agent_runtime_event(payload)


def test_agent_runtime_progress_stage_accepts_analyzing_images():
    event = validate_agent_runtime_event(
        {
            "type": "progress",
            "request_id": "request-001",
            "stage": "analyzing_images",
        }
    )

    assert event.type == "progress"
    assert event.stage == "analyzing_images"


# ---------------------------------------------------------------------------
# 任务 11：协议 1.3 的视觉来源字段与可复用候选。
# ---------------------------------------------------------------------------


def test_agent_runtime_vision_event_requires_source_fields():
    """
    视觉事件必须显式携带四个来源字段。

    缺任何一个都拒绝：analysis 只说"图上有什么"，缺了来源就
    等于把"来源未知"伪装成"某个默认模型产出的未修复结果"。
    """
    for field in (
        "model_name",
        "prompt_version",
        "persistence_schema_version",
        "repaired",
    ):
        payload = vision_event_payload()
        payload.pop(field)

        with pytest.raises(ValidationError):
            validate_agent_runtime_event(payload)


def test_agent_runtime_vision_event_source_fields_round_trip():
    """
    合法来源字段必须原样往返，并与黄金字节段逐字节一致。

    持久化结构版本是数据库结构的版本，分析的 schema_version 是
    分析对象自己的版本，两者绝不能互相代替。
    """
    event = validate_agent_runtime_event(
        json.loads(IMAGE_SUFFICIENT_EVENT_JSON)
    )

    assert event.model_name == "deepseek-flash"
    assert event.prompt_version == "vision-v1"
    assert event.persistence_schema_version == "vision-schema-v1"
    assert event.repaired is False
    assert (
        event.persistence_schema_version
        != event.analysis.schema_version
    )

    dumped = agent_runtime_event_adapter.dump_json(
        event
    ).decode("utf-8")

    assert VISION_SOURCE_FIELDS_JSON in dumped


@pytest.mark.parametrize(
    "overrides",
    [
        {"model_name": ""},
        {"model_name": "   "},
        {"model_name": " deepseek-flash "},
        {"prompt_version": "v" * 101},
        {"persistence_schema_version": "vision-schema-v1\n"},
        {"repaired": "false"},
        {"repaired": 0},
    ],
    ids=[
        "blank_model",
        "whitespace_model",
        "padded_model",
        "overlong_prompt",
        "trailing_newline_schema",
        "string_repaired",
        "int_repaired",
    ],
)
def test_agent_runtime_vision_event_rejects_invalid_source_fields(
    overrides: dict[str, Any],
):
    payload = vision_event_payload()
    payload.update(overrides)

    with pytest.raises(ValidationError):
        validate_agent_runtime_event(payload)


def test_agent_runtime_vision_event_accepts_source_version_boundary():
    """
    100 个字符是合法上界，且按字符数而不是字节数计算。
    """
    event = validate_agent_runtime_event(
        vision_event_payload(
            model_name="m" * MAX_VISION_SOURCE_VERSION_LENGTH,
        )
    )

    assert (
        len(event.model_name) == MAX_VISION_SOURCE_VERSION_LENGTH
    )

    with pytest.raises(ValidationError):
        validate_agent_runtime_event(
            vision_event_payload(
                model_name="模"
                * (MAX_VISION_SOURCE_VERSION_LENGTH + 1),
            )
        )


@pytest.mark.parametrize("value", [True, False])
def test_agent_runtime_vision_event_preserves_repaired(
    value: bool,
):
    """
    repaired 是来源事实，true / false 都必须原样保留。
    """
    event = validate_agent_runtime_event(
        vision_event_payload(repaired=value)
    )

    assert event.repaired is value

    dumped = agent_runtime_event_adapter.dump_json(
        event
    ).decode("utf-8")

    assert (
        '"repaired":' + ("true" if value else "false")
    ) in dumped


def test_agent_runtime_reusable_candidate_golden_json():
    """
    复用候选的序列化字节必须与黄金字面量逐字节一致。

    Go 侧 contract_test.go 用同一份字面量断言自己编出的候选，
    跨语言一致性由这两条断言共同保证。
    """
    candidate = AgentRuntimeReusableVisionAnalysis.model_validate(
        json.loads(REUSABLE_VISION_CANDIDATE_JSON)
    )

    assert (
        candidate.model_dump_json()
        == REUSABLE_VISION_CANDIDATE_JSON
    )


def test_agent_runtime_reusable_candidate_round_trips_in_request():
    payload = valid_image_request_payload()
    payload["reusable_vision_analysis"] = json.loads(
        REUSABLE_VISION_CANDIDATE_JSON
    )

    request = AgentRuntimeRequest.model_validate(payload)

    assert request.reusable_vision_analysis is not None
    assert request.reusable_vision_analysis.repaired is False

    serialized = request.model_dump_json()

    assert REUSABLE_VISION_CANDIDATE_JSON in serialized


@pytest.mark.parametrize(
    "mutate",
    [
        lambda candidate: candidate.pop("repaired"),
        lambda candidate: candidate.pop("model_name"),
        lambda candidate: candidate.pop("analysis"),
        lambda candidate: candidate.update(
            {"source_fingerprint": "ab" * 32}
        ),
    ],
    ids=[
        "missing_repaired",
        "missing_model_name",
        "missing_analysis",
        "unknown_field",
    ],
)
def test_agent_runtime_reusable_candidate_rejects_invalid_shape(
    mutate: Any,
):
    payload = valid_image_request_payload()
    payload["reusable_vision_analysis"] = json.loads(
        REUSABLE_VISION_CANDIDATE_JSON
    )
    mutate(payload["reusable_vision_analysis"])

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_reusable_candidate_only_for_image_main():
    """
    候选只允许用于带图主线：无图主线、旁路与两种复习模式一律拒绝。
    """
    accepted = valid_image_request_payload()
    accepted["reusable_vision_analysis"] = json.loads(
        REUSABLE_VISION_CANDIDATE_JSON
    )

    AgentRuntimeRequest.model_validate(accepted)

    without_images = valid_main_request_payload()
    without_images["reusable_vision_analysis"] = json.loads(
        REUSABLE_VISION_CANDIDATE_JSON
    )

    side = valid_image_request_payload()
    side["mode"] = "side"
    side["anchor_message_id"] = (
        "55555555-5555-4555-8555-555555555555"
    )
    side["side_thread_id"] = (
        "66666666-6666-4666-8666-666666666666"
    )
    side["context_policy"]["history_turn_limit"] = 3
    side["reusable_vision_analysis"] = json.loads(
        REUSABLE_VISION_CANDIDATE_JSON
    )

    review_generate = valid_review_request_payload()
    review_generate["reusable_vision_analysis"] = json.loads(
        REUSABLE_VISION_CANDIDATE_JSON
    )

    review_evaluate = valid_review_request_payload(
        mode="review_evaluate"
    )
    review_evaluate["reusable_vision_analysis"] = json.loads(
        REUSABLE_VISION_CANDIDATE_JSON
    )

    for label, payload in (
        ("without_images", without_images),
        ("side", side),
        ("review_generate", review_generate),
        ("review_evaluate", review_evaluate),
    ):
        with pytest.raises(ValidationError):
            AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "mutate",
    [
        lambda payload: payload["reusable_vision_analysis"][
            "analysis"
        ]["images"][0].update({"id": IMAGE_ID_TWO}),
        lambda payload: payload["reusable_vision_analysis"][
            "analysis"
        ]["images"].append(
            valid_image_analysis_payload(
                image_id=IMAGE_ID_TWO, ordinal=2
            )
        ),
        lambda payload: payload["images"].append(
            valid_image_payload(
                ordinal=2, image_id=IMAGE_ID_TWO
            )
        ),
        lambda payload: payload.pop("images"),
    ],
    ids=[
        "candidate_points_elsewhere",
        "candidate_has_extra_image",
        "request_has_extra_image",
        "request_has_no_images",
    ],
)
def test_agent_runtime_reusable_candidate_rejects_image_drift(
    mutate: Any,
):
    """
    候选内部的分析必须与本次请求的图片逐项一致，否则拒绝。
    """
    payload = valid_image_request_payload()
    payload["reusable_vision_analysis"] = json.loads(
        REUSABLE_VISION_CANDIDATE_JSON
    )
    mutate(payload)

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_request_omits_missing_reusable_candidate():
    """
    没有候选时字段完全不出现：不写 null，也不写空对象。

    这是纯文字请求除 contract_version 外与升级前逐字节一致的
    前提之一。
    """
    for payload in (
        valid_main_request_payload(),
        valid_image_request_payload(),
    ):
        request = AgentRuntimeRequest.model_validate(payload)

        assert (
            "reusable_vision_analysis"
            not in request.model_dump_json()
        )


def test_agent_runtime_reusable_candidate_max_size():
    """
    64 KiB 是最大合法分析内容：候选必须在协议边界接受上界、
    拒绝越界 1 字节，不能留给数据库约束兜底。
    """
    baseline = AgentRuntimeVisionAnalysis.model_validate(
        analysis_with_observation_text(
            MAX_VISION_OBSERVATIONS_PER_IMAGE
        )
    )
    target = (
        MAX_VISION_ANALYSIS_BYTES
        - compact_analysis_size(baseline)
        + MAX_VISION_OBSERVATIONS_PER_IMAGE
    )

    accepted = AgentRuntimeReusableVisionAnalysis.model_validate(
        {
            "analysis": analysis_with_observation_text(target),
            **vision_source_payload(repaired=True),
        }
    )

    assert accepted.repaired is True
    assert (
        compact_analysis_size(accepted.analysis)
        == MAX_VISION_ANALYSIS_BYTES
    )

    with pytest.raises(ValidationError):
        AgentRuntimeReusableVisionAnalysis.model_validate(
            {
                "analysis": analysis_with_observation_text(
                    target + 1
                ),
                **vision_source_payload(),
            }
        )


# --- 任务 12：协议 1.5 之前的澄清继续主线（现版本字面量为 1.5）---

CLARIFICATION_ID = "66666666-6666-4666-8666-666666666666"
CLARIFICATION_MESSAGE_ID = "55555555-5555-4555-8555-555555555555"
CLARIFICATION_SOURCE_MESSAGE = (
    "77777777-7777-4777-8777-777777777777"
)
CLARIFICATION_SOURCE_RUN = "88888888-8888-4888-8888-888888888888"

CLARIFICATION_SOURCE_QUESTION = "如图，AB 垂直于 CD，求角 x 的度数。"
CLARIFICATION_QUESTION = "请补充题目里缺失的角度条件。"
CLARIFICATION_ANSWER = "题干最后一行写的是求角 ABC 的度数。"

# Go 侧 contract_test.go 有同一份字面量：原运行里已经落库的
# needs_clarification 分析，逐字节一致。
CLARIFICATION_SOURCE_ANALYSIS_JSON = (
    '{"schema_version":"1",'
    '"status":"needs_clarification",'
    '"combined_problem_text":"如图，AB 垂直于 CD，求角 x 的度数。",'
    '"images":[{"id":'
    '"99999999-9999-4999-8999-999999999999",'
    '"ordinal":1,"transcribed_text":"题干与图形转写文本",'
    '"observations":['
    '{"text":"题干写明 AB 垂直于 CD",'
    '"evidence_source":"explicit_text","confidence":0.95,'
    '"region":{"image_id":'
    '"99999999-9999-4999-8999-999999999999",'
    '"x":0.25,"y":0.25,"width":0.5,"height":0.5}}],'
    '"quality_issues":["blur"]}],'
    '"cross_image_notes":[],'
    '"uncertainties":[{"description":"图上没有标注角 x 的具体度数",'
    '"image_ids":["99999999-9999-4999-8999-999999999999"]}],'
    '"clarification_question":"请补充题目里缺失的角度条件。"}'
)

# Go 侧 contract_test.go 有同一份字面量：澄清继续主线的黄金请求。
# 澄清上下文位于末尾，没有它的请求只把版本字面量从 1.3 换成 1.5。
CLARIFICATION_MAIN_REQUEST_JSON = (
    '{"contract_version":"1.5",'
    '"request_id":"clarification-main-1",'
    '"run_id":"11111111-1111-4111-8111-111111111111",'
    '"mode":"main",'
    '"memory_search_mode":"off",'
    '"user":{"id":"22222222-2222-4222-8222-222222222222",'
    '"role":"student"},'
    '"conversation":{"id":'
    '"33333333-3333-4333-8333-333333333333",'
    '"subject":"physics","education_stage":"high"},'
    '"message":{"id":'
    '"55555555-5555-4555-8555-555555555555",'
    '"sequence_number":8,'
    '"content":"题干最后一行写的是求角 ABC 的度数。"},'
    '"context_policy":{"before_sequence":8,'
    '"history_turn_limit":10,"memory_enabled":false},'
    '"side_thread_id":null,'
    '"anchor_message_id":null,'
    '"locale":"zh-CN",'
    '"deadline_at":"2026-09-15T20:00:00+08:00",'
    '"images":[{"id":"99999999-9999-4999-8999-999999999999",'
    '"ordinal":1,"mime_type":"image/png","size_bytes":123456,'
    '"width":1600,"height":900,'
    '"sha256":"0123456789abcdef0123456789abcdef'
    '0123456789abcdef0123456789abcdef",'
    '"fetch_url":"https://objects.test/vision/one.png?sig=fixed",'
    '"expires_at":"2099-01-01T00:00:00+08:00"}],'
    '"clarification_context":{"id":'
    '"66666666-6666-4666-8666-666666666666",'
    '"source_message_id":'
    '"77777777-7777-4777-8777-777777777777",'
    '"source_run_id":'
    '"88888888-8888-4888-8888-888888888888",'
    '"source_question_content":"如图，AB 垂直于 CD，求角 x 的度数。",'
    '"clarification_question":"请补充题目里缺失的角度条件。",'
    '"answer_content":"题干最后一行写的是求角 ABC 的度数。",'
    '"source_vision_analysis":{"analysis":'
    + CLARIFICATION_SOURCE_ANALYSIS_JSON
    + ","
    + VISION_SOURCE_FIELDS_JSON
    + "}}}"
)


def clarification_request_payload() -> dict[str, Any]:
    """
    返回一份合法的澄清继续主线请求。
    """
    return json.loads(CLARIFICATION_MAIN_REQUEST_JSON)


def clarification_context_view(
    payload: dict[str, Any],
) -> dict[str, Any]:
    """
    取出请求里的澄清上下文可变视图。
    """
    context = payload["clarification_context"]

    assert isinstance(context, dict)

    return context


def clarification_source_analysis_view(
    payload: dict[str, Any],
) -> dict[str, Any]:
    """
    取出澄清上下文里的来源分析可变视图。
    """
    analysis = clarification_context_view(payload)[
        "source_vision_analysis"
    ]["analysis"]

    assert isinstance(analysis, dict)

    return analysis


def test_agent_runtime_clarification_request_golden_bytes():
    """
    澄清继续请求的黄金字节：Go 写出的字节必须能被 Python 原样解析。

    与既有带图黄金请求同一口径：请求整体只做解析断言，不做
    整体重序列化——request_id 来自基类，Python 的序列化顺序与
    Go 结构体顺序在顶层本就不同。逐字节复现由下面的来源分析
    与可复用候选断言负责，它们的字段顺序与 Go 逐项一致。
    """
    request = AgentRuntimeRequest.model_validate_json(
        CLARIFICATION_MAIN_REQUEST_JSON
    )

    assert request.contract_version == "1.5"
    assert request.mode == "main"

    context = request.clarification_context

    assert context is not None
    assert str(context.id) == CLARIFICATION_ID
    assert str(context.source_message_id) == (
        CLARIFICATION_SOURCE_MESSAGE
    )
    assert str(context.source_run_id) == CLARIFICATION_SOURCE_RUN
    assert context.source_question_content == (
        CLARIFICATION_SOURCE_QUESTION
    )
    assert context.clarification_question == CLARIFICATION_QUESTION
    assert context.answer_content == CLARIFICATION_ANSWER

    assert request.message is not None
    assert request.message.content == CLARIFICATION_ANSWER

    source = context.source_vision_analysis

    assert source.analysis.status == "needs_clarification"
    assert source.analysis.clarification_question == (
        CLARIFICATION_QUESTION
    )
    assert len(source.analysis.uncertainties) == 1
    assert source.model_name == "deepseek-flash"
    assert source.prompt_version == "vision-v1"
    assert source.persistence_schema_version == "vision-schema-v1"
    assert source.repaired is False


def test_agent_runtime_clarification_source_analysis_golden_bytes():
    """
    来源分析字面量与 Go 侧逐字节一致：Python 解析后重新序列化
    必须得到同一串字节。
    """
    payload = json.loads(CLARIFICATION_SOURCE_ANALYSIS_JSON)

    analysis = AgentRuntimeVisionAnalysis.model_validate(payload)

    assert analysis.model_dump_json() == (
        CLARIFICATION_SOURCE_ANALYSIS_JSON
    )


@pytest.mark.parametrize(
    "mutate",
    [
        lambda payload: clarification_context_view(payload).update(
            {"status_hint": "pending"}
        ),
        lambda payload: payload["message"].update(
            {"content": "另一个问题"}
        ),
        lambda payload: clarification_source_analysis_view(
            payload
        ).update({"status": "sufficient"}),
        lambda payload: clarification_source_analysis_view(
            payload
        ).update({"clarification_question": "另一个澄清问题"}),
        lambda payload: clarification_source_analysis_view(
            payload
        )["images"][0].update({"id": IMAGE_ID_TWO}),
        lambda payload: clarification_source_analysis_view(
            payload
        )["images"][0].update({"ordinal": 2}),
        lambda payload: clarification_context_view(payload).update(
            {"source_question_content": ""}
        ),
        lambda payload: clarification_context_view(payload).update(
            {"clarification_question": ""}
        ),
        lambda payload: clarification_context_view(payload).update(
            {"answer_content": "", "source_vision_analysis": payload[
                "clarification_context"
            ]["source_vision_analysis"]}
        ),
        lambda payload: clarification_context_view(payload).update(
            {"id": "clarification-1"}
        ),
        lambda payload: clarification_context_view(payload).update(
            {"source_message_id": "message-1"}
        ),
        lambda payload: clarification_context_view(payload).update(
            {"source_run_id": "run-1"}
        ),
        lambda payload: clarification_context_view(payload)[
            "source_vision_analysis"
        ].pop("repaired"),
        lambda payload: clarification_context_view(payload)[
            "source_vision_analysis"
        ].pop("analysis"),
        lambda payload: clarification_context_view(payload).pop(
            "answer_content"
        ),
    ],
    ids=[
        "unknown_field",
        "message_content_mismatch",
        "source_status_not_clarification",
        "source_question_mismatch",
        "source_image_id_mismatch",
        "source_image_ordinal_drift",
        "empty_source_question",
        "empty_clarification_question",
        "empty_answer",
        "clarification_id_not_uuid",
        "source_message_id_not_uuid",
        "source_run_id_not_uuid",
        "source_missing_repaired",
        "source_missing_analysis",
        "context_missing_answer",
    ],
)
def test_agent_runtime_clarification_request_rejects_invalid_shape(
    mutate: Any,
):
    payload = clarification_request_payload()
    mutate(payload)

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_clarification_request_rejects_empty_answer_pair():
    """
    回答为空时消息正文也必须为空才一致；两处同时为空仍必须被拒绝。
    """
    payload = clarification_request_payload()
    clarification_context_view(payload)["answer_content"] = ""
    payload["message"]["content"] = ""

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


@pytest.mark.parametrize(
    "limit",
    [
        "source_question_content",
        "clarification_question",
        "answer_content",
    ],
)
def test_agent_runtime_clarification_request_rejects_overlong_texts(
    limit: str,
):
    """
    三个文本各自按冻结上限收口：超一个字符就拒绝。
    """
    payload = clarification_request_payload()
    context = clarification_context_view(payload)

    if limit == "source_question_content":
        context[limit] = "题" * (MAX_MAIN_QUESTION_LENGTH + 1)

    elif limit == "clarification_question":
        context[limit] = "问" * (
            MAX_VISION_CLARIFICATION_QUESTION_LENGTH + 1
        )
        clarification_source_analysis_view(payload)[
            limit
        ] = context[limit]
        context["answer_content"] = context["answer_content"]
    else:
        context[limit] = "答" * (MAX_CLARIFICATION_ANSWER_LENGTH + 1)
        payload["message"]["content"] = context[limit]

    with pytest.raises(ValidationError):
        AgentRuntimeRequest.model_validate(payload)


def test_agent_runtime_clarification_context_only_for_image_main():
    """
    澄清上下文只允许用于带图主线：无图主线、旁路与两种复习模式
    一律拒绝。
    """
    AgentRuntimeRequest.model_validate(clarification_request_payload())

    without_images = clarification_request_payload()
    without_images.pop("images")

    side = clarification_request_payload()
    side["mode"] = "side"
    side["side_thread_id"] = "66666666-6666-4666-8666-666666666666"
    side["anchor_message_id"] = (
        "77777777-7777-4777-8777-777777777777"
    )
    side["context_policy"]["history_turn_limit"] = 3

    review_generate = clarification_request_payload()
    review_generate["mode"] = "review_generate"

    review_evaluate = clarification_request_payload()
    review_evaluate["mode"] = "review_evaluate"

    for rejected in (
        without_images,
        side,
        review_generate,
        review_evaluate,
    ):
        with pytest.raises(ValidationError):
            AgentRuntimeRequest.model_validate(rejected)


def test_agent_runtime_plain_requests_omit_clarification_context():
    """
    没有澄清上下文时字段完全省略，不写 null。
    """
    payloads = [
        valid_main_request_payload(),
        valid_image_request_payload(),
        valid_review_request_payload(),
    ]

    side = valid_main_request_payload()
    side["mode"] = "side"
    side["side_thread_id"] = "66666666-6666-4666-8666-666666666666"
    side["anchor_message_id"] = (
        "77777777-7777-4777-8777-777777777777"
    )
    side["context_policy"]["history_turn_limit"] = 3
    payloads.append(side)

    for payload in payloads:
        request = AgentRuntimeRequest.model_validate(payload)

        assert "clarification_context" not in request.model_dump_json()


# ---------------------------------------------------------------------------
# 任务 14：协议 1.5 的选择/回答模式/通用继续、主结果载荷与轻量步骤
# ---------------------------------------------------------------------------


def _dual_path_request(**overrides: Any) -> dict[str, Any]:
    payload = valid_main_request_payload()
    payload["execution_selection"] = "dual_path"
    payload.update(overrides)
    return payload


def _main_answer_output(**overrides: Any) -> dict[str, Any]:
    output: dict[str, Any] = {
        "run_id": "11111111-1111-4111-8111-111111111111",
        "result_kind": "answer",
        "answer_mode": "auto",
        "execution_path": "agent",
        "upgraded_from_simple": False,
        "candidate_generation": 1,
        "candidate_id": "55555555-5555-4555-8555-555555555555",
        "check_strength": "semantic",
        "termination_reason": "answer_released",
        "body": "答案是 2。",
        "protocol_version": "1.5",
    }
    output.update(overrides)
    return output


def test_contract_version_is_1_5_and_rejects_1_4():
    assert AGENT_RUNTIME_CONTRACT_VERSION == "1.5"

    payload = valid_main_request_payload()
    payload["contract_version"] = "1.4"

    with pytest.raises(ValueError):
        AgentRuntimeRequest.model_validate(payload)


def test_selection_and_answer_mode_defaults_are_omitted_from_wire():
    request = AgentRuntimeRequest.model_validate(
        valid_main_request_payload()
    )

    assert request.execution_selection == "legacy"
    assert request.answer_mode == "auto"

    dumped = json.loads(request.model_dump_json())
    assert "execution_selection" not in dumped
    assert "answer_mode" not in dumped
    assert "continuation_context" not in dumped


def test_dual_path_selection_serializes_and_round_trips():
    payload = _dual_path_request(answer_mode="deep")
    request = AgentRuntimeRequest.model_validate(payload)

    dumped = json.loads(request.model_dump_json())
    assert dumped["execution_selection"] == "dual_path"
    assert dumped["answer_mode"] == "deep"

    rebuilt = AgentRuntimeRequest.model_validate(dumped)
    assert rebuilt.execution_selection == "dual_path"
    assert rebuilt.answer_mode == "deep"


def test_answer_mode_and_selection_are_main_only():
    side = valid_main_request_payload()
    side["mode"] = "side"
    side["side_thread_id"] = "66666666-6666-4666-8666-666666666666"
    side["anchor_message_id"] = "77777777-7777-4777-8777-777777777777"
    side["context_policy"]["history_turn_limit"] = 3

    side["execution_selection"] = "dual_path"
    with pytest.raises(ValueError):
        AgentRuntimeRequest.model_validate(side)

    side.pop("execution_selection")
    side["answer_mode"] = "deep"
    with pytest.raises(ValueError):
        AgentRuntimeRequest.model_validate(side)


def test_main_result_answer_kind_requires_semantic_for_agent_path():
    request = AgentRuntimeRequest.model_validate(_dual_path_request())
    payload = {
        "type": "completed",
        "request_id": request.request_id,
        "output": _main_answer_output(),
    }
    event = validate_agent_runtime_event_for_request(payload, request)

    assert event.output.result_kind == "answer"
    assert event.output.check_strength == "semantic"


def test_main_result_answer_kind_rejects_simple_semantic():
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            _main_answer_output(execution_path="simple_workflow")
        )


def test_main_result_clarification_kind_matrix():
    clarification = _main_answer_output(
        result_kind="clarification",
        execution_path="agent",
        check_strength=None,
        candidate_generation=None,
        candidate_id=None,
        termination_reason="clarification_released",
        body="请补充单位。",
        missing_information=["单位"],
    )
    # 缺补问缺项必须被拒。
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            {**clarification, "missing_information": []}
        )
    # 补问不得携带核查强度。
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            {**clarification, "check_strength": "structure"}
        )
    # 合法形态可解析。
    built = AgentRuntimeMainResultOutput.model_validate(clarification)
    assert built.result_kind == "clarification"
    assert built.missing_information == ("单位",)


def test_dual_path_completed_without_output_is_allowed_at_frame_level():
    """单帧结构层允许空收尾；"是否允许"由完整序列校验负责（图片三态例外）。"""
    request = AgentRuntimeRequest.model_validate(_dual_path_request())
    event = validate_agent_runtime_event_for_request(
        {
            "type": "completed",
            "request_id": request.request_id,
        },
        request,
    )
    assert event.output is None

    # 带主结果载荷时仍按请求逐项核对。
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            {
                "type": "completed",
                "request_id": request.request_id,
                "output": _main_answer_output(run_id="99999999-9999-4999-8999-999999999999"),
            },
            request,
        )


def test_legacy_request_rejects_main_result_and_step():
    request = AgentRuntimeRequest.model_validate(
        valid_main_request_payload()
    )
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            {
                "type": "completed",
                "request_id": request.request_id,
                "output": _main_answer_output(),
            },
            request,
        )
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            {
                "type": "step",
                "request_id": request.request_id,
                "step": {
                    "sequence": 1,
                    "role": "solver",
                    "stage": "calculating",
                    "status": "succeeded",
                },
            },
            request,
        )


def test_step_event_is_dual_path_only_and_carries_controlled_facts():
    request = AgentRuntimeRequest.model_validate(_dual_path_request())
    event = validate_agent_runtime_event_for_request(
        {
            "type": "step",
            "request_id": request.request_id,
            "step": {
                "sequence": 1,
                "role": "solver",
                "stage": "calculating",
                "action": "call_tool",
                "status": "succeeded",
                "duration_ms": 12,
                "evidence_refs": ["calc.evidence:1"],
            },
        },
        request,
    )
    assert event.step.sequence == 1
    assert event.step.action == "call_tool"

    # 非法角色与非法证据引用都被拒。
    with pytest.raises(ValueError):
        AgentRuntimeStep.model_validate(
            {
                "sequence": 1,
                "role": "not-a-role",
                "stage": "calculating",
                "status": "succeeded",
            }
        )
    with pytest.raises(ValueError):
        AgentRuntimeStep.model_validate(
            {
                "sequence": 1,
                "role": "solver",
                "stage": "calculating",
                "status": "succeeded",
                "evidence_refs": ["bad ref!"],
            }
        )


def test_main_result_usage_and_versions_may_be_absent_but_not_negative():
    built = AgentRuntimeMainResultOutput.model_validate(
        _main_answer_output()
    )
    assert built.charged_tokens is None

    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            _main_answer_output(charged_tokens=-1)
        )


def test_continuation_context_rules():
    continuation = {
        "source_run_id": "11111111-1111-4111-8111-111111111111",
        "source_message_id": "44444444-4444-4444-8444-444444444444",
        "source_question_content": "原题",
        "clarification_question": "请补充单位。",
        "answer_content": "单位是米。",
        "required_message_ids": [],
    }
    payload = _dual_path_request(continuation_context=continuation)
    payload["message"]["content"] = "单位是米。"
    request = AgentRuntimeRequest.model_validate(payload)
    assert request.continuation_context is not None

    # 非 dual_path 主线不接受通用继续。
    legacy = valid_main_request_payload()
    legacy["continuation_context"] = continuation
    with pytest.raises(ValueError):
        AgentRuntimeRequest.model_validate(legacy)

    # 回答正文必须与来源镜像逐字一致。
    mismatched = _dual_path_request(continuation_context=continuation)
    mismatched["message"]["content"] = "别的内容"
    with pytest.raises(ValueError):
        AgentRuntimeRequest.model_validate(mismatched)


def test_main_result_source_run_must_mirror_continuation_source():
    continuation = {
        "source_run_id": "88888888-8888-4888-8888-888888888888",
        "source_message_id": "44444444-4444-4444-8444-444444444444",
        "source_question_content": "原题",
        "clarification_question": "请补充单位。",
        "answer_content": "单位是米。",
        "required_message_ids": [],
    }
    payload = _dual_path_request(continuation_context=continuation)
    payload["message"] = {
        "id": "44444444-4444-4444-8444-444444444444",
        "sequence_number": 12,
        "content": "单位是米。",
    }
    request = AgentRuntimeRequest.model_validate(payload)

    # 缺来源运行：拒绝。
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            {
                "type": "completed",
                "request_id": request.request_id,
                "output": _main_answer_output(),
            },
            request,
        )

    # 如实镜像来源运行：接受。
    ok = validate_agent_runtime_event_for_request(
        {
            "type": "completed",
            "request_id": request.request_id,
            "output": _main_answer_output(
                source_run_id="88888888-8888-4888-8888-888888888888"
            ),
        },
        request,
    )
    assert str(ok.output.source_run_id) == "88888888-8888-4888-8888-888888888888"

    # 重指别的来源运行：拒绝。
    with pytest.raises(ValueError):
        validate_agent_runtime_event_for_request(
            {
                "type": "completed",
                "request_id": request.request_id,
                "output": _main_answer_output(
                    source_run_id="99999999-9999-4999-8999-999999999999"
                ),
            },
            request,
        )


def test_main_result_integers_reject_bool_string_and_float():
    """整数字段拒绝 bool、数字字符串与非整数浮点（严格类型）。"""
    for bad in (True, "1", 1.0, "0"):
        with pytest.raises(ValueError):
            AgentRuntimeMainResultOutput.model_validate(
                _main_answer_output(candidate_generation=bad)
            )

    for bad in (True, "12", 12.5):
        with pytest.raises(ValueError):
            AgentRuntimeMainResultOutput.model_validate(
                _main_answer_output(charged_tokens=bad)
            )

    with pytest.raises(ValueError):
        AgentRuntimeStep.model_validate(
            {
                "sequence": True,
                "role": "solver",
                "stage": "calculating",
                "status": "succeeded",
            }
        )


def test_step_integers_reject_bool_and_string():
    with pytest.raises(ValueError):
        AgentRuntimeStep.model_validate(
            {
                "sequence": "1",
                "role": "solver",
                "stage": "calculating",
                "status": "succeeded",
            }
        )
    with pytest.raises(ValueError):
        AgentRuntimeStep.model_validate(
            {
                "sequence": 1,
                "role": "solver",
                "stage": "calculating",
                "status": "succeeded",
                "duration_ms": True,
            }
        )


def test_main_result_candidate_identity_must_be_paired():
    """候选身份成对：只给代次或只给编号都拒绝。"""
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            _main_answer_output(candidate_id=None)
        )

    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            _main_answer_output(candidate_generation=None)
        )

    # 两者同时省略只允许用于非智能体路径。
    simple = AgentRuntimeMainResultOutput.model_validate(
        _main_answer_output(
            execution_path="simple_workflow",
            check_strength="structure",
            candidate_generation=None,
            candidate_id=None,
        )
    )
    assert simple.candidate_generation is None


def test_main_result_path_upgrade_and_mode_combinations():
    # 简化路径不得声称升级。
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            _main_answer_output(
                execution_path="simple_workflow",
                check_strength="structure",
                candidate_generation=None,
                candidate_id=None,
                upgraded_from_simple=True,
            )
        )

    # deep 只可能走完整智能体路径。
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            _main_answer_output(
                answer_mode="deep",
                execution_path="simple_workflow",
                check_strength="structure",
                candidate_generation=None,
                candidate_id=None,
            )
        )

    # 正式答案不得携带缺项；补问不得携带强度与候选身份。
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            _main_answer_output(missing_information=["单位"])
        )


def test_clarification_cannot_bypass_shared_combinations():
    """补问分支不得绕过答案分支的公共组合约束。"""
    base = _main_answer_output(
        result_kind="clarification",
        execution_path="simple_workflow",
        check_strength=None,
        candidate_generation=None,
        candidate_id=None,
        termination_reason="clarification_released",
        body="请补充单位。",
        missing_information=["单位"],
        answer_mode="concise",
    )

    # 合法简化补问。
    AgentRuntimeMainResultOutput.model_validate(base)

    # simple_workflow + deep：拒绝。
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate({**base, "answer_mode": "deep"})

    # simple_workflow + upgraded_from_simple：拒绝。
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            {**base, "upgraded_from_simple": True}
        )

    # simple_workflow + 候选身份：拒绝。
    with pytest.raises(ValueError):
        AgentRuntimeMainResultOutput.model_validate(
            {
                **base,
                "candidate_generation": 1,
                "candidate_id": "44444444-4444-4444-8444-444444444444",
            }
        )

    # 智能体路径补问：合法（deep 允许）。
    agent = {
        **base,
        "execution_path": "agent",
        "answer_mode": "deep",
    }
    AgentRuntimeMainResultOutput.model_validate(agent)


def test_main_result_frame_byte_budget_helper():
    """单帧真实 UTF-8 字节判定：字符上限不等于字节上限。"""
    from contracts.agent_runtime import (
        MAX_MAIN_RESULT_FRAME_BYTES,
        main_result_frame_fits,
    )

    assert MAX_MAIN_RESULT_FRAME_BYTES == 512 * 1024

    # 合法中文正文（字符上限）编码成完整帧后仍在字节上限内，但字节数
    # 明显大于字符数：字符上限不等于字节上限。
    chinese = "中" * 100_000
    output = AgentRuntimeMainResultOutput.model_validate(
        _main_answer_output(body=chinese)
    )
    frame = (
        '{"type":"completed","request_id":"r","output":'
        + output.model_dump_json()
        + "}"
    )
    frame_bytes = len(frame.encode("utf-8"))
    assert len(chinese) == 100_000
    assert frame_bytes > len(chinese)
    assert frame_bytes <= MAX_MAIN_RESULT_FRAME_BYTES
    assert main_result_frame_fits(frame) is True

    # 恰在边界内 / 恰超一字节：正反对照。
    inside = "x" * (MAX_MAIN_RESULT_FRAME_BYTES - 1)
    outside = "x" * (MAX_MAIN_RESULT_FRAME_BYTES + 1)
    assert main_result_frame_fits(inside) is True
    assert main_result_frame_fits(outside) is False

    # 转义与多字节字符：转义字符按编码后的真实字节计。
    escaped = '"' * 100_000  # 每个字符编码成 2 字节
    escaped_output = AgentRuntimeMainResultOutput.model_validate(
        _main_answer_output(body=escaped)
    )
    escaped_frame = escaped_output.model_dump_json()
    assert len(escaped_frame.encode("utf-8")) > len(escaped)

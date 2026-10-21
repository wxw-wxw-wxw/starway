"""
Agent Runtime 请求状态适配器测试。
"""

from types import SimpleNamespace

import pytest

from agent.runtime_adapter import (
    VISION_PROJECTION_HEADER,
    build_runtime_agent_state,
    build_runtime_agent_state_from_context,
)
from agent.vision_context import (
    VISION_EVIDENCE_RULES,
)
from contracts.agent_runtime import (
    AgentRuntimeRequest,
    AgentRuntimeVisionAnalysis,
)


def build_vision_analysis() -> AgentRuntimeVisionAnalysis:
    """
    构造一份协议内的结构化视觉分析。

    它天然不含任何来源字段：模型名、提示词版本、持久化结构版本
    与 repaired 都在服务层包装类上，不属于这个协议对象。
    """
    return AgentRuntimeVisionAnalysis.model_validate(
        {
            "schema_version": "1",
            "status": "sufficient",
            "images": [
                {
                    "id": (
                        "99999999-9999-4999-8999-999999999999"
                    ),
                    "ordinal": 1,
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
            "combined_problem_text": "求角 x 的度数。",
        }
    )


def build_request() -> AgentRuntimeRequest:
    """构造一个经过契约校验的 main 请求。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "go-request-001",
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
                "2026-09-09T20:00:00+08:00"
            ),
        }
    )


def build_main_context(turns: int = 0) -> SimpleNamespace:
    """
    构造一个只读 RuntimeContext 形状的主线上下文。

    这里只放适配器真正会读的字段，不引入数据库对象。
    """
    history = [
        SimpleNamespace(
            user_message=SimpleNamespace(
                role="user",
                content=f"历史问题 {index}",
            ),
            assistant_message=SimpleNamespace(
                role="assistant",
                content=f"历史回答 {index}",
            ),
        )
        for index in range(1, turns + 1)
    ]

    return SimpleNamespace(
        main=SimpleNamespace(
            history=history,
            retrieval_candidates=SimpleNamespace(items=()),
        )
    )


def test_build_runtime_agent_state_preserves_identity():
    """
    Go 的请求编号、用户编号和问题信息
    必须准确进入 AgentState。
    """
    request = AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "go-request-001",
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
                "2026-09-09T20:00:00+08:00"
            ),
        }
    )

    state = build_runtime_agent_state(request)

    assert state.request_id == "go-request-001"
    assert state.user_id == (
        "22222222-2222-4222-8222-222222222222"
    )
    assert state.username is None
    assert state.question == "请解释动量守恒定律。"
    assert state.subject == "physics"
    assert state.education_stage == "high"

    assert state.history == []
    assert state.memories == []
    assert state.final_answer is None
    assert state.conversation_persisted is False


def test_build_runtime_agent_state_keeps_plain_question_verbatim():
    """
    没有视觉分析时，问题文本逐字符保持不变。
    """
    request = build_request()

    state = build_runtime_agent_state(request)

    assert state.question == request.message.content
    assert state.runtime_vision_context is None

    assert VISION_EVIDENCE_RULES not in state.question


def test_build_runtime_agent_state_injects_vision_context_once():
    """
    传入视觉分析时：完整分析只注入一次，
    同一份紧凑 JSON 另存 runtime_vision_context。
    """
    request = build_request()

    analysis = build_vision_analysis()

    compact_analysis = analysis.model_dump_json(
        exclude_none=True
    )

    state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    assert state.runtime_vision_context == compact_analysis

    # 原始问题、结构化分析、证据规则各出现一次，没有重复注入。
    assert state.question.count(compact_analysis) == 1
    assert (
        state.question.count(request.message.content)
        == 1
    )
    assert (
        state.question.count(VISION_EVIDENCE_RULES)
        == 1
    )

    assert state.question.startswith(
        f"用户原始问题：\n{request.message.content}\n\n"
        "系统生成的结构化图片分析：\n"
    )
    assert state.question.endswith(VISION_EVIDENCE_RULES)

    # 分析正文确实进了问题文本，而不是只存了一个标记。
    assert '"status":"sufficient"' in compact_analysis
    assert "求角 x 的度数。" in state.question


def test_build_runtime_agent_state_vision_context_is_deterministic():
    """
    同一份分析的两次适配必须得到逐字符相同的问题文本。
    """
    request = build_request()

    analysis = build_vision_analysis()

    first_state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    second_state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    assert first_state.question == second_state.question
    assert (
        first_state.runtime_vision_context
        == second_state.runtime_vision_context
    )


def test_build_runtime_agent_state_vision_context_excludes_source_fields():
    """
    注入的视觉上下文不得携带来源字段。

    模型名、提示词版本、持久化结构版本与 repaired 都在服务层
    包装类上；这一轮不随视觉上下文进入 AgentState 或被发送出去。
    """
    request = build_request()

    state = build_runtime_agent_state(
        request,
        vision_analysis=build_vision_analysis(),
    )

    for forbidden in (
        "vision-test-model",
        "vision-prompt-v1",
        "2026-09-vision-1",
        "repaired",
        "model_name",
        "prompt_version",
        "persistence_schema_version",
        "fetch_url",
        "sha256",
        "base64",
    ):
        assert forbidden not in state.question
        assert (
            forbidden
            not in state.runtime_vision_context
        )


def test_build_runtime_agent_state_from_context_keeps_vision_injection():
    """
    历史加载不得再次注入或清空视觉上下文。

    视觉注入发生在上下文加载之前，一旦在这里重复追加，
    问题文本就会出现第二份分析；一旦在这里清空，
    系统提示词又会丢掉视觉证据规则。
    """
    request = build_request()

    analysis = build_vision_analysis()

    state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    question_before = state.question
    vision_context_before = state.runtime_vision_context

    build_runtime_agent_state_from_context(
        state,
        build_main_context(turns=2),
    )

    assert state.question == question_before
    assert (
        state.runtime_vision_context
        == vision_context_before
    )

    assert state.question.count(analysis.model_dump_json(
        exclude_none=True
    )) == 1

    assert len(state.history) == 4


def test_build_runtime_agent_state_from_context_keeps_plain_question():
    """
    纯文字路径同样不受历史加载影响。
    """
    request = build_request()

    state = build_runtime_agent_state(request)

    build_runtime_agent_state_from_context(
        state,
        build_main_context(turns=1),
    )

    assert state.question == request.message.content
    assert state.runtime_vision_context is None
    assert len(state.history) == 2


# --- 任务 12：澄清继续的上下文适配 -----------------------------------------

CLARIFICATION_ID = "66666666-6666-4666-8666-666666666666"

CLARIFICATION_SOURCE_MESSAGE_ID = (
    "77777777-7777-4777-8777-777777777777"
)

CLARIFICATION_SOURCE_RUN_ID = (
    "88888888-8888-4888-8888-888888888888"
)

CLARIFICATION_IMAGE_ID = "99999999-9999-4999-8999-999999999999"

CLARIFICATION_SOURCE_QUESTION = "如图，AB 垂直于 CD，求角 x 的度数。"

CLARIFICATION_QUESTION = "请补充题目里缺失的角度条件。"

CLARIFICATION_ANSWER = "题干最后一行写的是求角 ABC 的度数。"

CLARIFICATION_IMAGE_SHA256 = "0123456789abcdef" * 4


def build_clarification_analysis() -> AgentRuntimeVisionAnalysis:
    """构造一份与当前请求图片对应的澄清来源分析。"""
    return AgentRuntimeVisionAnalysis.model_validate(
        {
            "schema_version": "1",
            "status": "needs_clarification",
            "images": [
                {
                    "id": CLARIFICATION_IMAGE_ID,
                    "ordinal": 1,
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
            "uncertainties": [
                {
                    "description": "图上没有标注角 x 的度数",
                    "image_ids": [CLARIFICATION_IMAGE_ID],
                }
            ],
            "combined_problem_text": CLARIFICATION_SOURCE_QUESTION,
            "clarification_question": CLARIFICATION_QUESTION,
        }
    )


def build_clarification_request() -> AgentRuntimeRequest:
    """构造回答澄清、继续主线的请求：一句回答 + 同一批图片。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "go-clarification-request",
            "run_id": (
                "12121212-1212-4212-8212-121212121212"
            ),
            "mode": "main",
            "memory_search_mode": "off",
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
                "sequence_number": 12,
                "content": CLARIFICATION_ANSWER,
            },
            "context_policy": {
                "before_sequence": 12,
                "history_turn_limit": 10,
                "memory_enabled": False,
            },
            "images": [
                {
                    "id": CLARIFICATION_IMAGE_ID,
                    "ordinal": 1,
                    "mime_type": "image/png",
                    "size_bytes": 2048,
                    "width": 640,
                    "height": 480,
                    "sha256": CLARIFICATION_IMAGE_SHA256,
                    "fetch_url": (
                        "https://objects.test/vision/"
                        f"{CLARIFICATION_IMAGE_ID}.png?sig=fixed"
                    ),
                    "expires_at": "2099-01-01T00:00:00+08:00",
                }
            ],
            "clarification_context": {
                "id": CLARIFICATION_ID,
                "source_message_id": (
                    CLARIFICATION_SOURCE_MESSAGE_ID
                ),
                "source_run_id": CLARIFICATION_SOURCE_RUN_ID,
                "source_question_content": (
                    CLARIFICATION_SOURCE_QUESTION
                ),
                "clarification_question": (
                    CLARIFICATION_QUESTION
                ),
                "answer_content": CLARIFICATION_ANSWER,
                "source_vision_analysis": {
                    "analysis": (
                        build_clarification_analysis().model_dump()
                    ),
                    "model_name": "vision-test-model",
                    "prompt_version": "vision-initial-v1",
                    "persistence_schema_version": (
                        "vision-analysis-v1"
                    ),
                    "repaired": False,
                },
            },
            "anchor_message_id": None,
            "locale": "zh-CN",
            "deadline_at": "2099-01-01T00:00:00+08:00",
        }
    )


def test_build_runtime_agent_state_clarification_carries_all_three_parts():
    """
    规划器必须同时看到原问题、用户澄清与本次结构化分析。

    新的用户消息只有一句回答；只看这一句，规划与解题拿到的就是
    一个脱离题干的问题。
    """
    request = build_clarification_request()

    analysis = (
        request.clarification_context.source_vision_analysis.analysis
    )

    compact_analysis = analysis.model_dump_json(
        exclude_none=True
    )

    state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    # 三段按固定顺序各就各位：原问题在最前，分析在最后。
    assert state.question.startswith(
        f"用户原始问题：\n{CLARIFICATION_SOURCE_QUESTION}\n\n"
        f"用户补充的澄清回答：\n{CLARIFICATION_ANSWER}\n\n"
        "系统生成的结构化图片分析：\n"
    )
    assert state.question.endswith(VISION_EVIDENCE_RULES)

    # 澄清回答不在分析 JSON 里，出现一次即恰好来自单独成段的那份。
    assert state.question.count(CLARIFICATION_ANSWER) == 1

    # 完整分析注入一次，证据规则一次，没有重复注入。
    assert state.question.count(compact_analysis) == 1
    assert state.question.count(VISION_EVIDENCE_RULES) == 1

    # 视觉上下文只存一份，且与注入正文是同一份序列化结果。
    assert state.runtime_vision_context == compact_analysis

    # 问题文本不等于那句回答：新的用户消息只是材料之一。
    assert state.question != request.message.content

    assert state.request_id == "go-clarification-request"
    assert state.subject == "physics"
    assert state.education_stage == "high"


def test_build_runtime_agent_state_clarification_is_deterministic():
    """同一份澄清请求的两次适配必须逐字符相同。"""
    request = build_clarification_request()

    analysis = (
        request.clarification_context.source_vision_analysis.analysis
    )

    first_state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    second_state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    assert first_state.question == second_state.question
    assert (
        first_state.runtime_vision_context
        == second_state.runtime_vision_context
    )


def test_build_runtime_agent_state_clarification_excludes_source_fields():
    """澄清上下文同样不得携带来源字段与图片地址。"""
    request = build_clarification_request()

    analysis = (
        request.clarification_context.source_vision_analysis.analysis
    )

    state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    for forbidden in (
        "vision-test-model",
        "vision-initial-v1",
        "vision-analysis-v1",
        "repaired",
        "model_name",
        "prompt_version",
        "persistence_schema_version",
        "fetch_url",
        "sha256",
        "base64",
        "objects.test",
        "sig=",
    ):
        assert forbidden not in state.question
        assert (
            forbidden
            not in state.runtime_vision_context
        )


def test_build_runtime_agent_state_from_context_keeps_clarification_question():
    """历史加载不得改写或重复注入澄清继续的问题文本。"""
    request = build_clarification_request()

    analysis = (
        request.clarification_context.source_vision_analysis.analysis
    )

    state = build_runtime_agent_state(
        request,
        vision_analysis=analysis,
    )

    question_before = state.question
    vision_context_before = state.runtime_vision_context

    build_runtime_agent_state_from_context(
        state,
        build_main_context(turns=2),
    )

    assert state.question == question_before
    assert (
        state.runtime_vision_context
        == vision_context_before
    )

    assert state.question.count(CLARIFICATION_ANSWER) == 1
    assert (
        state.question.count(
            analysis.model_dump_json(exclude_none=True)
        )
        == 1
    )

    assert len(state.history) == 4


def test_build_runtime_agent_state_clarification_requires_current_analysis():
    """
    澄清继续缺少本次结构化分析时必须响亮失败。

    执行器只在视觉结论为 sufficient、即已经拿到本次分析之后才创建
    AgentState；一旦适配器悄悄退回"只有一句回答"的问题文本，规划与
    解题就会在没有任何题干的情况下继续。
    """
    request = build_clarification_request()

    with pytest.raises(ValueError):
        build_runtime_agent_state(request)

# --- 任务 13：历史图片视觉投影的唯一转换边界 -------------------------------

HISTORY_PROJECTION = "视觉状态：sufficient\n题目：求角 A 的度数"


def build_vision_turn(
    index: int,
    *,
    projection: str | None = None,
    status: str = "sufficient",
) -> SimpleNamespace:
    """构造一条带可选视觉投影的历史轮次。"""
    return SimpleNamespace(
        user_message=SimpleNamespace(
            role="user",
            content=f"历史问题 {index}",
        ),
        assistant_message=SimpleNamespace(
            role="assistant",
            content=f"历史回答 {index}",
        ),
        vision_context=(
            None
            if projection is None
            else SimpleNamespace(
                status=status,
                compact_projection=projection,
            )
        ),
    )


def build_vision_context(turns: list[SimpleNamespace]) -> SimpleNamespace:
    """构造与 build_main_context 同形状、但带视觉投影的主线上下文。"""
    return SimpleNamespace(
        main=SimpleNamespace(
            history=turns,
            retrieval_candidates=SimpleNamespace(items=()),
        )
    )


def test_build_runtime_agent_state_appends_projection_to_its_own_turn():
    """投影只追加到对应的历史用户消息，助手消息与纯文字轮次保持不变。"""
    context = build_vision_context(
        [
            build_vision_turn(1, projection=HISTORY_PROJECTION),
            build_vision_turn(2),
        ]
    )

    state = build_runtime_agent_state(build_request(), context=context)

    assert state.history[0]["content"] == (
        f"历史问题 1\n\n{VISION_PROJECTION_HEADER}\n{HISTORY_PROJECTION}"
    )
    assert state.history[0]["content"].count(VISION_PROJECTION_HEADER) == 1
    assert state.history[1]["content"] == "历史回答 1"
    assert VISION_PROJECTION_HEADER not in state.history[1]["content"]
    assert state.history[2]["content"] == "历史问题 2"
    assert state.history[3]["content"] == "历史回答 2"
    assert len(state.history) == 4


def test_build_runtime_agent_state_keeps_plain_history_verbatim():
    """没有投影的历史轮次必须逐字符保持原正文。"""
    context = build_main_context(turns=2)

    state = build_runtime_agent_state(build_request(), context=context)

    assert [message["content"] for message in state.history] == [
        "历史问题 1",
        "历史回答 1",
        "历史问题 2",
        "历史回答 2",
    ]
    assert VISION_PROJECTION_HEADER not in repr(state.history)


def test_history_projection_is_shared_by_both_adaptation_paths():
    """两条适配路径必须复用同一转换边界，产出逐字符相同的历史。"""
    context = build_vision_context(
        [
            build_vision_turn(1, projection=HISTORY_PROJECTION),
            build_vision_turn(
                2,
                status="needs_reupload",
                projection="视觉状态：needs_reupload\n图片模糊，无法辨认",
            ),
        ]
    )

    from_request = build_runtime_agent_state(
        build_request(),
        context=context,
    )
    from_context = build_runtime_agent_state(build_request())
    build_runtime_agent_state_from_context(from_context, context)

    assert from_request.history == from_context.history
    assert from_request.history[0]["content"].count(
        VISION_PROJECTION_HEADER
    ) == 1
    assert from_request.history[2]["content"].count(
        VISION_PROJECTION_HEADER
    ) == 1


def test_history_projection_never_carries_image_locators():
    """普通历史只带状态与有界投影，不带完整分析、对象键或图片地址。"""
    context = build_vision_context(
        [build_vision_turn(1, projection=HISTORY_PROJECTION)]
    )

    state = build_runtime_agent_state(build_request(), context=context)

    rendered = repr(state.history)
    for hidden in (
        "analysis_json",
        "combined_problem_text",
        "object_key",
        "fetch_url",
        "sha256",
        "http",
        "vision-test-model",
        "prompt_version",
    ):
        assert hidden not in rendered


def test_clarification_keeps_full_context_when_source_turn_left_history():
    """来源轮次被窗口裁掉后，澄清继续仍必须携带完整强制上下文。"""
    request = build_clarification_request()
    compact_analysis = build_clarification_analysis().model_dump_json(
        exclude_none=True
    )

    # 历史里只有更早的无关轮次，来源轮次已不在窗口内。
    context = build_vision_context([build_vision_turn(3)])

    state = build_runtime_agent_state(
        request,
        context=context,
        vision_analysis=build_clarification_analysis(),
    )

    assert CLARIFICATION_SOURCE_QUESTION in state.question
    assert CLARIFICATION_QUESTION in state.question
    assert CLARIFICATION_ANSWER in state.question
    assert state.question.count(compact_analysis) == 1
    assert state.runtime_vision_context == compact_analysis
    assert len(state.history) == 2

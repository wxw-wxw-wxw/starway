"""旁路工作流与统一上下文构建器集成测试。"""

from datetime import UTC, datetime, timedelta
from uuid import UUID

import pytest

from agent.side_workflow import run_side_workflow
from contracts.memory import (  # 构造旁路检索结果与复习公开摘录。
    MemoryReviewExcerpt,
    MemorySearchCandidate,
    MemorySearchResponse,
)
from core.runtime_config import AgentRuntimeMemorySettings
from contracts.agent_runtime import AgentRuntimeRequest
from services.memory_context_builder import SIDE_ANCHOR_LABEL
from services.runtime_context_repository import (
    RuntimeLearningProfile,
    RuntimeMessage,
    RuntimeOverviewSummary,
    RuntimePinnedMemory,
    SideRuntimeContext,
    RuntimeSideTurn,
    RuntimeTurn,
)
from services.token_budget import PinnedContextTooLarge


NOW = datetime.now(UTC)
USER_ID = UUID("22222222-2222-4222-8222-222222222222")
CONVERSATION_ID = UUID("33333333-3333-4333-8333-333333333333")
ANCHOR_ID = UUID("55555555-5555-4555-8555-555555555555")


class FakeLLMClient:
    """记录消息并模拟无网络的流式回答客户端。"""

    def __init__(self, chunks: tuple[str, ...] = ("旁路回答",)):
        self.chunks = chunks
        self.calls: list[dict[str, object]] = []

    async def stream_chat(self, **kwargs):
        self.calls.append(kwargs)
        for chunk in self.chunks:
            yield chunk


def request(
    *,
    question: str = "为什么这里能用这个公式？",
    memory_search_mode: str = "auto",
) -> AgentRuntimeRequest:
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "side-context-test",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": "side",
            "memory_search_mode": memory_search_mode,
            "user": {"id": str(USER_ID), "role": "student"},
            "conversation": {
                "id": str(CONVERSATION_ID),
                "subject": "physics",
                "education_stage": "high",
            },
            "message": {
                "id": "44444444-4444-4444-8444-444444444444",
                "sequence_number": 3,
                "content": question,
            },
            "context_policy": {
                "before_sequence": 3,
                "history_turn_limit": 3,
                "memory_enabled": False,
            },
            "anchor_message_id": str(ANCHOR_ID),
            "side_thread_id": "66666666-6666-4666-8666-666666666666",
            "locale": "zh-CN",
            "deadline_at": (NOW + timedelta(minutes=5)).isoformat(),
        }
    )


def runtime_context(
    *,
    profile_enabled: bool | None = True,
    pin_content: str = "",
    pin_anchor: bool = False,
) -> object:
    anchor = RuntimeMessage(
        id=ANCHOR_ID,
        sequence_number=2,
        role="assistant",
        content="主回答锚点：匀加速公式。",
        status="completed",
        created_at=NOW,
    )
    main_turn = RuntimeTurn(
        user_message=RuntimeMessage(
            id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
            sequence_number=1,
            role="user",
            content="怎样判断运动状态？",
            status="completed",
            created_at=NOW,
        ),
        assistant_message=anchor,
    )
    profile = None
    if profile_enabled is not None:
        profile = RuntimeLearningProfile(
            user_id=USER_ID,
            education_stage="high",
            grade_level="高二",
            primary_subject="physics",
            learning_goal="理解运动学概念",
            detail_level="detailed",
            guidance_mode="hint_first",
            prefer_examples=True,
            prefer_formulas=True,
            prefer_visuals=False,
            proactive_correction=True,
            review_reminders=True,
            personalization_enabled=profile_enabled,
            version=1,
        )
    pin = None
    if pin_content:
        pin = RuntimePinnedMemory(
            id=UUID("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
            conversation_id=CONVERSATION_ID,
            message_id=(
                ANCHOR_ID
                if pin_anchor
                else UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc")
            ),
            message_version=1,
            message_content=(
                anchor.content if pin_anchor else pin_content
            ),
            version=1,
        )
    return SideRuntimeContext(
        anchor_message=anchor,
        main_history=(main_turn,),
        summary_content="旁路讨论总览摘要。",
        side_history=(
            RuntimeSideTurn(
                turn_number=1,
                question_content="旁路上一问。",
                answer_content="旁路上一答。",
            ),
            RuntimeSideTurn(
                turn_number=2,
                question_content="旁路第二问。",
                answer_content="旁路第二答。",
            ),
        ),
        pin=pin,
        profile=profile,
        overview=RuntimeOverviewSummary(
            summary_type="overview",
            start_position=1,
            end_position=1,
            content="旁路讨论总览摘要。",
            coverage_version=1,
            version=1,
        ),
        personalization_enabled=profile_enabled is not False,
    )


def review_runtime_context() -> SideRuntimeContext:
    """构造复习结束后的追问上下文：没有主线历史，只有公开反馈锚点。"""
    return SideRuntimeContext(
        anchor_message=RuntimeMessage(
            id=ANCHOR_ID,
            sequence_number=6,
            role="assistant",
            content="解法正确，因式分解用得很稳。",
            status="completed",
            created_at=NOW,
        ),
        main_history=(),
        summary_content=None,
        side_history=(),
        review_anchor=MemoryReviewExcerpt(
            ordinal=2,
            question_content="解方程 3x - 4 = 11。",
            student_answer="x = 5",
            public_feedback="结果正确，注意写出移项依据。",
        ),
        personalization_enabled=False,
    )


class FakeMemorySearchService:
    """记录旁路搜索请求并返回固定候选，不访问真实向量服务。"""

    def __init__(self, response: MemorySearchResponse) -> None:
        self.response = response
        self.requests = []

    async def search(self, search_request):
        self.requests.append(search_request)
        return self.response


async def collect_chunks(stream) -> list[str]:
    """消费流式工作流的输出片段。"""
    return [chunk async for chunk in stream]


@pytest.mark.asyncio
async def test_side_workflow_uses_shared_context_builder_and_keeps_streaming():
    """旁路通过共享 Builder 注入全部上下文并只调用模型一次。"""
    client = FakeLLMClient(("", "旁路", "回答"))
    chunks = await collect_chunks(
        run_side_workflow(
            request=request(),
            context=runtime_context(
                pin_content="必须完整保留的 Pin 内容。"
            ),
            llm_client=client,
            model="test-model",
            temperature=0.2,
            memory_settings=AgentRuntimeMemorySettings(),
        )
    )

    assert chunks == ["旁路", "回答"]
    assert len(client.calls) == 1
    messages = client.calls[0]["messages"]
    assert isinstance(messages, list)
    combined = "\n".join(message["content"] for message in messages)
    assert "主回答锚点：匀加速公式。" in combined
    assert combined.count("主回答锚点：匀加速公式。") == 1
    assert "必须完整保留的 Pin 内容。" in combined
    assert "高二" in combined
    assert "旁路讨论总览摘要。" in combined
    assert "旁路上一问。" in combined
    assert "旁路第二问。" in combined
    assert "旁路第二答。" in combined
    assert messages[-1] == {
        "role": "user",
        "content": "为什么这里能用这个公式？",
    }


@pytest.mark.asyncio
async def test_side_workflow_deduplicates_anchor_when_it_is_the_pin():
    """同一条主回答兼作锚点和 Pin 时，只向模型提供一份。"""
    client = FakeLLMClient()
    context = runtime_context(
        pin_content="主回答锚点：匀加速公式。",
        pin_anchor=True,
    )

    await collect_chunks(
        run_side_workflow(
            request=request(memory_search_mode="off"),
            context=context,
            llm_client=client,
            model="test-model",
            temperature=0.2,
            memory_settings=AgentRuntimeMemorySettings(),
        )
    )

    messages = client.calls[0]["messages"]
    combined = "\n".join(message["content"] for message in messages)
    assert combined.count("主回答锚点：匀加速公式。") == 1
    assert len(context.main_history) == 1
    assert len(context.side_history) == 2


@pytest.mark.asyncio
async def test_side_history_reference_searches_without_changing_main_history():
    """旁路提及历史时检索学习记忆，但不改写主线或旁路原始历史。"""
    question = "根据我上次的错误，继续解释这个公式。"
    candidate = MemorySearchCandidate(
        memory_id=UUID("dddddddd-dddd-4ddd-8ddd-dddddddddddd"),
        memory_type="learning_event",
        summary="学生曾把速度和加速度混淆。",
        relevance=0.93,
        confidence=0.8,
        source_type="side_interaction",
        source_id=UUID("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"),
        occurred_at=NOW,
    )
    search_service = FakeMemorySearchService(
        MemorySearchResponse(candidates=(candidate,))
    )
    client = FakeLLMClient()
    context = runtime_context(pin_content="必须保留的固定推导。")
    original_main_history = context.main_history
    original_side_history = context.side_history

    await collect_chunks(
        run_side_workflow(
            request=request(question=question),
            context=context,
            llm_client=client,
            model="test-model",
            temperature=0.2,
            memory_settings=AgentRuntimeMemorySettings(),
            memory_search_service=search_service,
        )
    )

    assert len(search_service.requests) == 1
    search_request = search_service.requests[0]
    assert search_request.user_id == USER_ID
    assert ANCHOR_ID in search_request.excluded_source_ids
    assert context.pin.message_id in search_request.excluded_source_ids
    assert any(
        item.scope_type == "side"
        and item.start_position == 1
        and item.end_position == 2
        for item in search_request.excluded_ranges
    )
    messages = client.calls[0]["messages"]
    combined = "\n".join(message["content"] for message in messages)
    assert "学生曾把速度和加速度混淆。" in combined
    assert combined.count("主回答锚点：匀加速公式。") == 1
    assert context.main_history is original_main_history
    assert context.side_history is original_side_history


@pytest.mark.asyncio
async def test_side_workflow_respects_disabled_personalization():
    """画像关闭时旁路仍保留锚点与摘要，但不注入画像。"""
    client = FakeLLMClient()
    search_service = FakeMemorySearchService(MemorySearchResponse(candidates=()))
    await collect_chunks(
        run_side_workflow(
            request=request(
                question="请搜索我的学习记录。",
                memory_search_mode="force",
            ),
            context=runtime_context(profile_enabled=False),
            llm_client=client,
            model="test-model",
            temperature=0.2,
            memory_settings=AgentRuntimeMemorySettings(),
            memory_search_service=search_service,
        )
    )

    messages = client.calls[0]["messages"]
    combined = "\n".join(message["content"] for message in messages)
    assert "主回答锚点：匀加速公式。" in combined
    assert "旁路讨论总览摘要。" in combined
    assert "精简用户画像" not in combined
    assert "高二" not in combined
    assert search_service.requests == []


@pytest.mark.asyncio
async def test_side_workflow_injects_review_public_anchor_into_anchor_slot():
    """复习追问把公开题目、学生作答与公开反馈合并进锚点，且只出现一次。"""
    client = FakeLLMClient()
    context = review_runtime_context()
    original_anchor = context.anchor_message

    await collect_chunks(
        run_side_workflow(
            request=request(question="为什么两边都要除以 3？", memory_search_mode="off"),
            context=context,
            llm_client=client,
            model="test-model",
            temperature=0.2,
            memory_settings=AgentRuntimeMemorySettings(),
        )
    )

    messages = client.calls[0]["messages"]
    combined = "\n".join(message["content"] for message in messages)
    assert "【复习第 2 题的公开题目】\n解方程 3x - 4 = 11。" in combined
    assert "【学生当时的作答】\nx = 5" in combined
    assert "【当时的公开反馈】\n结果正确，注意写出移项依据。" in combined
    assert messages[1]["content"].startswith(f"{SIDE_ANCHOR_LABEL}\n【复习第 2 题的公开题目】")
    # 锚点身份不变：同一条公开反馈只出现一次，且原始锚点对象未被改写。
    assert combined.count("【当时的公开反馈】") == 1
    assert context.anchor_message is original_anchor
    assert context.anchor_message.content == "解法正确，因式分解用得很稳。"
    assert messages[-1] == {
        "role": "user",
        "content": "为什么两边都要除以 3？",
    }


@pytest.mark.asyncio
async def test_side_workflow_keeps_main_anchor_without_review_excerpt():
    """普通主会话追问没有复习锚点时，锚点正文保持原样。"""
    client = FakeLLMClient()
    context = runtime_context()

    await collect_chunks(
        run_side_workflow(
            request=request(memory_search_mode="off"),
            context=context,
            llm_client=client,
            model="test-model",
            temperature=0.2,
            memory_settings=AgentRuntimeMemorySettings(),
        )
    )

    messages = client.calls[0]["messages"]
    combined = "\n".join(message["content"] for message in messages)
    assert context.review_anchor is None
    assert "【复习第" not in combined
    assert combined.count("主回答锚点：匀加速公式。") == 1


@pytest.mark.asyncio
async def test_side_workflow_rejects_pin_when_physical_window_is_insufficient():
    """旁路的大 Pin 超出真实窗口时不裁剪并返回安全错误。"""
    settings = AgentRuntimeMemorySettings(
        side_context_window_tokens=16_000,
        side_context_soft_limit_tokens=6_000,
        side_context_hard_limit_tokens=8_000,
        side_output_reserve_tokens=1_000,
    )
    stream = run_side_workflow(
        request=request(),
        context=runtime_context(pin_content="固定内容" * 20_000),
        llm_client=FakeLLMClient(),
        model="test-model",
        temperature=0.2,
        memory_settings=settings,
    )

    with pytest.raises(PinnedContextTooLarge):
        await collect_chunks(stream)

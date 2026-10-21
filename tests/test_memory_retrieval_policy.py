"""主线记忆检索策略测试，不连接真实数据库或向量服务。"""

from datetime import UTC, datetime, timedelta
from dataclasses import replace  # 构造只改变个性化开关的不可变上下文。
from types import SimpleNamespace
from uuid import UUID

import pytest

from contracts.agent_runtime import AgentRuntimeRequest
from contracts.memory import MemorySearchCandidate, MemorySearchResponse
from services.memory_retrieval_policy import (
    MemoryRetrievalPolicy,
    should_search_memory,
)
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeMessage,
    RuntimeOverviewSummary,
    RuntimePinnedMemory,
    RuntimeSideTurn,
    SideRuntimeContext,
    RuntimeTurn,
)
from services.runtime_stream_service import RuntimeWorkflowExecutionError


USER_ID = UUID("22222222-2222-4222-8222-222222222222")
CONVERSATION_ID = UUID("33333333-3333-4333-8333-333333333333")
CURRENT_MESSAGE_ID = UUID("44444444-4444-4444-8444-444444444444")
PIN_MESSAGE_ID = UUID("55555555-5555-4555-8555-555555555555")
NOW = datetime(2026, 9, 13, tzinfo=UTC)


def runtime_request(
    mode: str = "auto",
    question: str = "请解释这个公式。",
    run_mode: str = "main",
) -> AgentRuntimeRequest:
    is_side = run_mode == "side"
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "memory-policy-request",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": run_mode,
            "memory_search_mode": mode,
            "user": {"id": str(USER_ID), "role": "student"},
            "conversation": {
                "id": str(CONVERSATION_ID),
                "subject": "physics",
                "education_stage": "high",
            },
            "message": {
                "id": str(CURRENT_MESSAGE_ID),
                "sequence_number": 8,
                "content": question,
            },
            "context_policy": {
                "before_sequence": 8,
                "history_turn_limit": 3 if is_side else 10,
                "memory_enabled": False,
            },
            "anchor_message_id": (
                "99999999-9999-4999-8999-999999999999"
                if is_side
                else None
            ),
            "side_thread_id": (
                "88888888-8888-4888-8888-888888888888"
                if is_side
                else None
            ),
            "locale": "zh-CN",
            "deadline_at": (NOW + timedelta(minutes=5)).isoformat(),
        }
    )


def runtime_context() -> MainRuntimeContext:
    return MainRuntimeContext(
        history=(
            RuntimeTurn(
                user_message=RuntimeMessage(
                    id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
                    sequence_number=3,
                    role="user",
                    content="上一轮问题",
                    status="completed",
                    created_at=NOW,
                ),
                assistant_message=RuntimeMessage(
                    id=UUID("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
                    sequence_number=4,
                    role="assistant",
                    content="上一轮回答",
                    status="completed",
                    created_at=NOW,
                ),
            ),
        ),
        pin=RuntimePinnedMemory(
            id=UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc"),
            conversation_id=CONVERSATION_ID,
            message_id=PIN_MESSAGE_ID,
            message_version=2,
            message_content="固定解题过程",
            version=1,
            message_sequence_number=6,
        ),
        overview=RuntimeOverviewSummary(
            summary_type="overview",
            start_position=1,
            end_position=2,
            content="早期会话总览",
            coverage_version=1,
            version=1,
        ),
    )


def side_runtime_context() -> SideRuntimeContext:
    main = runtime_context()
    return SideRuntimeContext(
        anchor_message=RuntimeMessage(
            id=UUID("99999999-9999-4999-8999-999999999999"),
            sequence_number=7,
            role="assistant",
            content="主回答锚点",
            status="completed",
            created_at=NOW,
        ),
        main_history=main.history,
        summary_content="旁路线程总览",
        side_history=(
            RuntimeSideTurn(
                turn_number=2,
                question_content="上一轮旁路问题",
                answer_content="上一轮旁路回答",
            ),
        ),
        pin=main.pin,
        profile=main.profile,
        overview=RuntimeOverviewSummary(
            summary_type="overview",
            start_position=1,
            end_position=1,
            content="旁路早期摘要",
            coverage_version=1,
            version=1,
        ),
    )


def planner_state(question: str) -> SimpleNamespace:
    return SimpleNamespace(
        question=question,
        plan=SimpleNamespace(
            question_type="concept",
            knowledge_points=["动量守恒"],
        ),
    )


class FakeMemorySearchService:
    def __init__(self, response=None, error: Exception | None = None) -> None:
        self.response = response or MemorySearchResponse(candidates=())
        self.error = error
        self.requests = []

    async def search(self, request):
        self.requests.append(request)
        if self.error is not None:
            raise self.error
        return self.response


@pytest.mark.asyncio
async def test_auto_skips_simple_independent_question():
    service = FakeMemorySearchService()
    policy = MemoryRetrievalPolicy(service)
    state = planner_state("请解释这个公式。")

    candidates = await policy.retrieve(
        request=runtime_request(),
        context=runtime_context(),
        state=state,
    )

    assert candidates == ()
    assert service.requests == []
    assert not should_search_memory(state.question, state.plan)


@pytest.mark.asyncio
async def test_auto_searches_personal_history_and_excludes_visible_context():
    learned = MemorySearchCandidate(
        memory_id=UUID("dddddddd-dddd-4ddd-8ddd-dddddddddddd"),
        memory_type="learning_event",
        summary="学生曾把作用力与反作用力混淆。",
        relevance=0.91,
        confidence=0.8,
        source_type="conversation",
        source_id=UUID("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"),
        occurred_at=NOW,
    )
    service = FakeMemorySearchService(
        MemorySearchResponse(candidates=(learned,))
    )
    question = "根据我上次的错误，帮我复习相关知识点。"
    state = planner_state(question)

    candidates = await MemoryRetrievalPolicy(service).retrieve(
        request=runtime_request(question=question),
        context=runtime_context(),
        state=state,
    )

    assert len(candidates) == 1
    assert candidates[0].kind == "learning_event"
    assert candidates[0].content == learned.summary
    search_request = service.requests[0]
    assert "动量守恒" in search_request.query
    assert search_request.subject == "physics"
    assert search_request.education_stage == "high"
    assert CURRENT_MESSAGE_ID in search_request.excluded_source_ids
    assert PIN_MESSAGE_ID in search_request.excluded_source_ids
    assert any(
        item.start_position == 3 and item.end_position == 4
        for item in search_request.excluded_ranges
    )
    assert any(
        item.start_position == 5 and item.end_position == 6
        for item in search_request.excluded_ranges
    )
    assert any(
        item.start_position == 1 and item.end_position == 2
        for item in search_request.excluded_ranges
    )


@pytest.mark.asyncio
async def test_auto_search_failure_falls_back_without_failing_answer():
    service = FakeMemorySearchService(error=RuntimeError("database details"))

    candidates = await MemoryRetrievalPolicy(service).retrieve(
        request=runtime_request(question="你还记得上次说过什么吗？"),
        context=runtime_context(),
        state=planner_state("你还记得上次说过什么吗？"),
    )

    assert candidates == ()
    assert len(service.requests) == 1


@pytest.mark.asyncio
async def test_force_searches_and_returns_retryable_safe_error_on_failure():
    service = FakeMemorySearchService(error=RuntimeError("private details"))

    with pytest.raises(RuntimeWorkflowExecutionError) as error:
        await MemoryRetrievalPolicy(service).retrieve(
            request=runtime_request("force"),
            context=runtime_context(),
            state=planner_state("请解释这个公式。"),
        )

    assert error.value.code == "memory_search_unavailable"
    assert error.value.retryable is True
    assert "private details" not in str(error.value)
    assert len(service.requests) == 1


def test_complexity_alone_does_not_trigger_memory_search():
    state = SimpleNamespace(
        question="请完整推导这个复杂的物理题。",
        plan=SimpleNamespace(
            question_type="calculation",
            knowledge_points=["动量守恒"],
        ),
    )

    assert not should_search_memory(state.question, state.plan)


@pytest.mark.asyncio
async def test_side_auto_search_excludes_anchor_recent_ranges_and_pin():
    learned = MemorySearchCandidate(
        memory_id=UUID("dddddddd-dddd-4ddd-8ddd-dddddddddddd"),
        memory_type="learning_event",
        summary="旁路相关学习事件",
        relevance=0.92,
        source_type="side_interaction",
        source_id=UUID("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"),
        occurred_at=NOW,
    )
    service = FakeMemorySearchService(
        MemorySearchResponse(candidates=(learned,))
    )
    question = "根据我上次的错误，继续讲这个公式。"

    candidates = await MemoryRetrievalPolicy(service).retrieve(
        request=runtime_request(
            question=question,
            run_mode="side",
        ),
        context=side_runtime_context(),
        question=question,
    )

    assert len(candidates) == 1
    search_request = service.requests[0]
    assert UUID("99999999-9999-4999-8999-999999999999") in search_request.excluded_source_ids
    assert PIN_MESSAGE_ID in search_request.excluded_source_ids
    assert any(
        item.scope_type == "side"
        and item.start_position == 2
        and item.end_position == 2
        for item in search_request.excluded_ranges
    )
    assert any(
        item.scope_type == "side"
        and item.start_position == 1
        and item.end_position == 1
        for item in search_request.excluded_ranges
    )


@pytest.mark.asyncio
async def test_disabled_personalization_skips_even_forced_search():
    service = FakeMemorySearchService()
    context = replace(runtime_context(), personalization_enabled=False)

    candidates = await MemoryRetrievalPolicy(service).retrieve(
        request=runtime_request("force"),
        context=context,
        question="请搜索我的学习记录。",
    )

    assert candidates == ()
    assert service.requests == []

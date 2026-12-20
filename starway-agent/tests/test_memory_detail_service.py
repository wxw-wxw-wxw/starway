"""记忆详情服务的来源授权、主线和旁路解析测试。"""

from datetime import UTC, datetime  # 为真实候选行构造带时区的时间。
from uuid import UUID  # 使用确定的用户、记忆和来源标识。

import pytest  # 运行异步来源读取测试。
from pydantic import ValidationError  # 确认复习来源结构拒绝隐藏字段。

from contracts.memory import (  # 构造仅包含用户和记忆 ID 的请求。
    MemoryDetailRequest,
    MemoryReviewExcerpt,
)
from services.memory_detail_service import (  # 验证授权读取和来源片段配对。
    CONTEXT_SUMMARY_DETAIL_SQL,
    LEARNING_EVENT_DETAIL_SQL,
    MAIN_RANGE_SOURCE_SQL,
    MAIN_RUN_SOURCE_SQL,
    REVIEW_ANCHOR_SOURCE_SQL,
    REVIEW_SOURCE_SQL,
    SIDE_INTERACTION_SOURCE_SQL,
    SIDE_RANGE_SOURCE_SQL,
    MemoryDetailNotFound,
    MemoryDetailService,
    load_review_anchor,
)


class FakeDetailPool:
    """按 SQL 类型返回固定记录，并保留全部鉴权参数。"""

    def __init__(self) -> None:
        self.fetchrow_calls: list[tuple[str, tuple[object, ...]]] = []
        self.fetch_calls: list[tuple[str, tuple[object, ...]]] = []
        self.event_row: dict[str, object] | None = None
        self.summary_row: dict[str, object] | None = None
        self.source_row: dict[str, object] | None = None
        self.source_rows: list[dict[str, object]] = []
        self.review_rows: list[dict[str, object]] = []
        self.anchor_row: dict[str, object] | None = None

    async def fetchrow(self, query: str, *args: object):
        self.fetchrow_calls.append((query, args))
        if query == LEARNING_EVENT_DETAIL_SQL:
            return self.event_row
        if query == CONTEXT_SUMMARY_DETAIL_SQL:
            return self.summary_row
        if query == SIDE_INTERACTION_SOURCE_SQL:
            return self.source_row
        if query == REVIEW_ANCHOR_SOURCE_SQL:
            return self.anchor_row
        return None

    async def fetch(self, query: str, *args: object):
        self.fetch_calls.append((query, args))
        if query == REVIEW_SOURCE_SQL:
            return self.review_rows
        if query in {MAIN_RUN_SOURCE_SQL, MAIN_RANGE_SOURCE_SQL, SIDE_RANGE_SOURCE_SQL}:
            return self.source_rows
        return []


def _review_detail_request() -> MemoryDetailRequest:
    return MemoryDetailRequest(
        user_id=UUID("60000000-0000-4000-8000-000000000001"),
        memory_id=UUID("10000000-0000-4000-8000-000000000101"),
    )


def _detail_request() -> MemoryDetailRequest:
    return MemoryDetailRequest(
        user_id=UUID("60000000-0000-4000-8000-000000000001"),
        memory_id=UUID("10000000-0000-4000-8000-000000000001"),
    )


@pytest.mark.asyncio
async def test_memory_detail_reads_completed_main_run_for_authorized_user() -> None:
    """学习事件只以已授权 ID 定位，并按主线运行配对问答。"""
    pool = FakeDetailPool()
    pool.event_row = {
        "id": _detail_request().memory_id,
        "summary": "学生遗漏了法向力方向。",
        "source_type": "main",
        "source_id": UUID("30000000-0000-4000-8000-000000000001"),
        "conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
        "source_agent_run_id": UUID("40000000-0000-4000-8000-000000000001"),
        "occurred_at": datetime(2026, 9, 13, tzinfo=UTC),
        "confidence": 0.8,
    }
    pool.source_rows = [
        {
            "conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
            "id": UUID("30000000-0000-4000-8000-000000000001"),
            "sequence_number": 11,
            "role": "user",
            "content": "法向力方向怎么判断？",
        },
        {
            "conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
            "id": UUID("30000000-0000-4000-8000-000000000002"),
            "sequence_number": 12,
            "role": "assistant",
            "content": "法向力垂直于接触面并指向物体。",
        },
    ]

    detail = await MemoryDetailService(pool).get_detail(_detail_request())

    assert detail.memory_type == "learning_event"
    assert len(detail.fragments) == 1
    assert detail.fragments[0].position == 11
    assert detail.fragments[0].user_content == "法向力方向怎么判断？"
    assert detail.fragments[0].assistant_content == "法向力垂直于接触面并指向物体。"
    assert pool.fetch_calls[0][0] == MAIN_RUN_SOURCE_SQL
    assert pool.fetch_calls[0][1] == (
        _detail_request().user_id,
        pool.event_row["source_agent_run_id"],
    )


@pytest.mark.asyncio
async def test_memory_detail_reads_side_event_and_side_summary() -> None:
    """旁路学习事件及摘要片段只返回已完成的旁路问答。"""
    pool = FakeDetailPool()
    pool.event_row = {
        "id": _detail_request().memory_id,
        "summary": "学生追问了作用力与反作用力。",
        "source_type": "side",
        "source_id": UUID("30000000-0000-4000-8000-000000000001"),
        "conversation_id": None,
        "source_agent_run_id": None,
        "occurred_at": datetime(2026, 9, 13, tzinfo=UTC),
        "confidence": 0.6,
    }
    pool.source_row = {
        "conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
        "side_thread_id": UUID("50000000-0000-4000-8000-000000000001"),
        "id": UUID("30000000-0000-4000-8000-000000000001"),
        "turn_number": 3,
        "question_content": "这两个力为什么不平衡？",
        "answer_content": "它们作用在不同物体上。",
    }

    event_detail = await MemoryDetailService(pool).get_detail(_detail_request())

    assert event_detail.conversation_id == UUID("20000000-0000-4000-8000-000000000001")
    assert event_detail.fragments[0].position == 3
    assert pool.fetchrow_calls[-1][0] == SIDE_INTERACTION_SOURCE_SQL

    pool.event_row = None
    pool.summary_row = {
        "id": _detail_request().memory_id,
        "scope_type": "side",
        "conversation_id": None,
        "side_thread_id": UUID("50000000-0000-4000-8000-000000000001"),
        "owner_conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
        "start_position": 1,
        "end_position": 3,
        "content": "旁路讨论了作用力与反作用力。",
        "updated_at": datetime(2026, 9, 13, tzinfo=UTC),
    }
    pool.source_rows = [
        {
            "turn_number": 3,
            "question_content": "这两个力为什么不平衡？",
            "answer_content": "它们作用在不同物体上。",
        }
    ]

    summary_detail = await MemoryDetailService(pool).get_detail(_detail_request())

    assert summary_detail.memory_type == "context_summary_segment"
    assert summary_detail.scope_type == "side"
    assert summary_detail.scope_id == pool.summary_row["side_thread_id"]
    assert pool.fetch_calls[-1][0] == SIDE_RANGE_SOURCE_SQL
    assert pool.fetch_calls[-1][1][1] == _detail_request().user_id


@pytest.mark.asyncio
async def test_memory_detail_reads_main_summary_and_hides_foreign_memory() -> None:
    """主线分段摘要按序号配对；不属于用户的 ID 统一视为不存在。"""
    pool = FakeDetailPool()
    pool.summary_row = {
        "id": _detail_request().memory_id,
        "scope_type": "main",
        "conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
        "side_thread_id": None,
        "owner_conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
        "start_position": 1,
        "end_position": 4,
        "content": "主线讨论了牛顿第二定律。",
        "updated_at": datetime(2026, 9, 13, tzinfo=UTC),
    }
    pool.source_rows = [
        {
            "id": UUID("30000000-0000-4000-8000-000000000001"),
            "sequence_number": 1,
            "role": "user",
            "content": "什么是牛顿第二定律？",
        },
        {
            "id": UUID("30000000-0000-4000-8000-000000000002"),
            "sequence_number": 2,
            "role": "assistant",
            "content": "合外力等于质量乘以加速度。",
        },
        {
            "id": UUID("30000000-0000-4000-8000-000000000003"),
            "sequence_number": 3,
            "role": "user",
            "content": "什么时候适用？",
        },
        {
            "id": UUID("30000000-0000-4000-8000-000000000004"),
            "sequence_number": 4,
            "role": "assistant",
            "content": "在惯性参考系中适用。",
        },
    ]

    detail = await MemoryDetailService(pool).get_detail(_detail_request())

    assert len(detail.fragments) == 2
    assert [fragment.position for fragment in detail.fragments] == [1, 3]
    assert pool.fetch_calls[-1][0] == MAIN_RANGE_SOURCE_SQL
    assert pool.fetch_calls[-1][1] == (
        pool.summary_row["conversation_id"],
        _detail_request().user_id,
        1,
        4,
    )

    pool.summary_row = None
    with pytest.raises(MemoryDetailNotFound):
        await MemoryDetailService(pool).get_detail(_detail_request())
    assert pool.fetchrow_calls[0][1] == (
        _detail_request().user_id,
        _detail_request().memory_id,
    )


@pytest.mark.asyncio
async def test_memory_detail_reads_review_source_public_fields_only() -> None:
    """复习来源按会话联表校验，只返回公开题目、学生答案和公开反馈。"""
    pool = FakeDetailPool()
    pool.event_row = {
        "id": _review_detail_request().memory_id,
        "summary": "这场复习一次通过了一元一次方程。",
        "source_type": "review",
        "source_id": UUID("90000000-0000-4000-8000-000000000001"),
        "conversation_id": UUID("20000000-0000-4000-8000-000000000009"),
        "source_agent_run_id": None,
        "occurred_at": datetime(2026, 9, 15, tzinfo=UTC),
        "confidence": 0.9,
    }
    pool.review_rows = [
        {
            "ordinal": 1,
            "conversation_id": UUID("20000000-0000-4000-8000-000000000009"),
            "question_content": "解方程 2x + 3 = 7。",
            "student_answer": "x = 2",
            "public_feedback": "解答正确，检验步骤完整。",
        }
    ]

    detail = await MemoryDetailService(pool).get_detail(
        _review_detail_request()
    )

    assert detail.source_type == "review"
    # 复习来源不混入主线/旁路问答片段。
    assert detail.fragments == ()
    assert len(detail.review_excerpts) == 1
    excerpt = detail.review_excerpts[0]
    assert excerpt.ordinal == 1
    assert excerpt.question_content == "解方程 2x + 3 = 7。"
    assert excerpt.student_answer == "x = 2"
    assert excerpt.public_feedback == "解答正确，检验步骤完整。"
    # 结构白名单就是安全边界：隐藏字段无法通过详情泄漏。
    assert set(excerpt.model_dump()) == {
        "ordinal",
        "question_content",
        "student_answer",
        "public_feedback",
    }
    with pytest.raises(ValidationError):
        MemoryReviewExcerpt(
            ordinal=1,
            question_content="题目",
            student_answer="答案",
            public_feedback="反馈",
            standard_answer="x = 2",
        )
    assert detail.conversation_id == pool.review_rows[0]["conversation_id"]
    review_query, review_args = pool.fetch_calls[-1]
    assert review_query == REVIEW_SOURCE_SQL
    assert review_args == (
        _review_detail_request().user_id,
        pool.event_row["source_id"],
        pool.event_row["conversation_id"],
    )
    for column in (
        "session.user_id = $1::uuid",
        "session.deleted_at IS NULL",
        "conversation.user_id = $1::uuid",
        "conversation.conversation_type = 'review'",
        "item.status = 'completed'",
        "public_feedback",
    ):
        assert column in review_query
    for hidden in (
        "standard_answer",
        "grading_rules",
        "evaluation_reason",
        "question_snapshot",
    ):
        assert hidden not in review_query


@pytest.mark.asyncio
async def test_memory_detail_review_source_without_authorized_rows() -> None:
    """复习来源缺少归属校验结果时返回空白名单，不猜测来源。"""
    pool = FakeDetailPool()
    pool.event_row = {
        "id": _review_detail_request().memory_id,
        "summary": "这场复习没有可读的公开题目。",
        "source_type": "review",
        "source_id": None,
        "conversation_id": None,
        "source_agent_run_id": None,
        "occurred_at": datetime(2026, 9, 15, tzinfo=UTC),
        "confidence": 0.5,
    }

    detail = await MemoryDetailService(pool).get_detail(
        _review_detail_request()
    )

    assert detail.review_excerpts == ()
    assert detail.fragments == ()
    assert pool.fetch_calls == []

    pool.event_row["source_id"] = UUID(
        "90000000-0000-4000-8000-000000000001"
    )
    pool.review_rows = []
    empty = await MemoryDetailService(pool).get_detail(
        _review_detail_request()
    )

    assert empty.review_excerpts == ()
    assert pool.fetch_calls[-1][0] == REVIEW_SOURCE_SQL


@pytest.mark.asyncio
async def test_review_anchor_loader_reads_public_fields_by_feedback_message() -> None:
    """复习追问锚点只按公开反馈消息定位，字段与授权条件沿用复习白名单。"""
    pool = FakeDetailPool()
    user_id = UUID("60000000-0000-4000-8000-000000000001")
    conversation_id = UUID("20000000-0000-4000-8000-000000000009")
    anchor_message_id = UUID("70000000-0000-4000-8000-000000000001")
    pool.anchor_row = {
        "ordinal": 2,
        "question_content": "解方程 3x - 4 = 11。",
        "student_answer": "x = 5",
        "public_feedback": "结果正确，注意写出移项依据。",
    }

    excerpt = await load_review_anchor(
        pool,
        user_id=user_id,
        conversation_id=conversation_id,
        anchor_message_id=anchor_message_id,
    )

    assert excerpt is not None
    assert excerpt.ordinal == 2
    assert excerpt.question_content == "解方程 3x - 4 = 11。"
    assert excerpt.student_answer == "x = 5"
    assert excerpt.public_feedback == "结果正确，注意写出移项依据。"
    # 结构白名单就是安全边界：隐藏字段读不进追问上下文。
    assert set(excerpt.model_dump()) == {
        "ordinal",
        "question_content",
        "student_answer",
        "public_feedback",
    }

    query, args = pool.fetchrow_calls[-1]
    assert query == REVIEW_ANCHOR_SOURCE_SQL
    assert args == (user_id, conversation_id, anchor_message_id)
    for column in (
        "session.user_id = $1::uuid",
        "session.deleted_at IS NULL",
        "conversation.user_id = $1::uuid",
        "conversation.conversation_type = 'review'",
        "item.feedback_message_id = $3::uuid",
        "item.status = 'completed'",
        "question_message.status = 'completed'",
        "answer_message.status = 'completed'",
        "feedback_message.status = 'completed'",
    ):
        assert column in query
    for hidden in (
        "standard_answer",
        "grading_rules",
        "evaluation_reason",
        "question_snapshot",
        "evaluation_result",
        "hint_count",
    ):
        assert hidden not in query


@pytest.mark.asyncio
async def test_review_anchor_loader_returns_nothing_without_public_content() -> None:
    """锚点不存在、或公开题目与公开反馈缺失时都不猜测内容。"""
    pool = FakeDetailPool()
    user_id = UUID("60000000-0000-4000-8000-000000000001")
    conversation_id = UUID("20000000-0000-4000-8000-000000000009")
    anchor_message_id = UUID("70000000-0000-4000-8000-000000000001")

    missing = await load_review_anchor(
        pool,
        user_id=user_id,
        conversation_id=conversation_id,
        anchor_message_id=anchor_message_id,
    )
    assert missing is None
    assert pool.fetchrow_calls[-1][0] == REVIEW_ANCHOR_SOURCE_SQL

    # 反馈还没写回时公开反馈是空串，白名单读取同样为空。
    pool.anchor_row = {
        "ordinal": 1,
        "question_content": "解方程 2x + 3 = 7。",
        "student_answer": "x = 2",
        "public_feedback": "   ",
    }
    empty = await load_review_anchor(
        pool,
        user_id=user_id,
        conversation_id=conversation_id,
        anchor_message_id=anchor_message_id,
    )
    assert empty is None

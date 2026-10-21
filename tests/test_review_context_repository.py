"""复习只读上下文仓储的所有权、降级和预算测试。"""

import asyncio  # 验证查询超时和延迟连接池替身。
from datetime import UTC, datetime, timedelta
from typing import Any
from uuid import UUID

import pytest

from contracts.agent_runtime import AgentRuntimeRequest
from contracts.memory import (
    MemoryDetailResponse,
    MemorySearchCandidate,
    MemorySearchResponse,
    MemorySourceFragment,
)
from services.memory_detail_service import (
    MemoryDetailError,
    MemoryDetailNotFound,
)
from services.memory_search_service import MemorySearchError
from services.review_context_repository import (
    MAX_REVIEW_CONTEXT_EVENT_COUNT,
    MAX_REVIEW_CONTEXT_EVENT_TOKENS,
    MAX_REVIEW_CONTEXT_HISTORY_COUNT,
    MAX_REVIEW_CONTEXT_HISTORY_TOKENS,
    MAX_REVIEW_CONTEXT_PROFILE_TOKENS,
    MAX_REVIEW_CONTEXT_SOURCE_COUNT,
    MAX_REVIEW_CONTEXT_SOURCE_TOKENS,
    RECENT_KNOWLEDGE_POINT_EVENT_SQL,
    REVIEW_CONTEXT_SYSTEM_RULES,
    REVIEW_HISTORY_SQL,
    REVIEW_ITEM_IDENTITY_SQL,
    REVIEW_PLAN_CONTEXT_SQL,
    REVIEW_SESSION_CONTEXT_SQL,
    REVIEW_TARGET_ITEM_SQL,
    ReviewContextError,
    ReviewContextRepository,
    _trim_text_to_tokens,
)
from services.runtime_context_repository import (
    RuntimeContextRepository,
)
from services.token_budget import estimate_text_tokens


NOW = datetime(2026, 9, 15, 4, 0, tzinfo=UTC)
USER_ID = UUID("60000000-0000-4000-8000-000000000001")
OTHER_USER_ID = UUID("60000000-0000-4000-8000-000000000002")
CONVERSATION_ID = UUID("20000000-0000-4000-8000-000000000001")
PLAN_ID = UUID("80000000-0000-4000-8000-000000000001")
SESSION_ID = UUID("90000000-0000-4000-8000-000000000001")
ITEM_ID = UUID("a0000000-0000-4000-8000-000000000002")
KNOWLEDGE_POINT_ID = UUID("b0000000-0000-4000-8000-000000000001")
TRIGGER_EVENT_ID = UUID("10000000-0000-4000-8000-000000000001")
CREATED_EVENT_ID = UUID("10000000-0000-4000-8000-000000000002")
MEMORY_ID = UUID("10000000-0000-4000-8000-000000000003")
SUMMARY_MEMORY_ID = UUID("10000000-0000-4000-8000-000000000004")


def review_request(
    *,
    mode: str = "review_generate",
    subject: str = "math",
    education_stage: str = "high",
) -> AgentRuntimeRequest:
    """构造最小复习运行请求。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": f"review-context-{mode}",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": mode,
            "user": {"id": str(USER_ID), "role": "student"},
            "conversation": {
                "id": str(CONVERSATION_ID),
                "subject": subject,
                "education_stage": education_stage,
            },
            "message": None,
            "context_policy": None,
            "anchor_message_id": None,
            "side_thread_id": None,
            "review_session_id": str(SESSION_ID),
            "review_item_id": str(ITEM_ID),
            "locale": "zh-CN",
            "deadline_at": (
                datetime.now(UTC) + timedelta(minutes=2)
            ).isoformat(),
        }
    )


def session_row() -> dict[str, Any]:
    """返回已授权的复习会话联表行。"""
    return {
        "session_id": SESSION_ID,
        "session_status": "generating",
        "session_start_stage": 2,
        "session_item_count": 1,
        "session_review_plan_id": PLAN_ID,
        "session_conversation_id": CONVERSATION_ID,
    }


def plan_row() -> dict[str, Any]:
    """返回已授权的复习计划与知识点联表行。"""
    return {
        "plan_id": PLAN_ID,
        "plan_stage": 2,
        "plan_status": "active",
        "plan_next_review_at": NOW,
        "plan_last_reviewed_at": None,
        "plan_created_event_id": CREATED_EVENT_ID,
        "plan_trigger_event_id": TRIGGER_EVENT_ID,
        "knowledge_point_id": KNOWLEDGE_POINT_ID,
        "knowledge_point_canonical_key": (
            "math.high.equation."
            "linear_equation_one_variable"
        ),
        "knowledge_point_display_name": "一元一次方程",
        "knowledge_point_subject": "math",
        "knowledge_point_education_stage": "high",
        "knowledge_point_origin": "catalog",
        "knowledge_point_status": "canonical",
    }


def identity_row() -> dict[str, Any]:
    """返回出题模式使用的题目身份行。"""
    return {
        "item_id": ITEM_ID,
        "item_ordinal": 2,
        "item_difficulty": "medium",
        "item_status": "pending_generation",
    }


def target_row() -> dict[str, Any]:
    """返回评价模式使用的题目、学生答案和隐藏字段行。"""
    return {
        "item_id": ITEM_ID,
        "item_ordinal": 2,
        "item_difficulty": "medium",
        "item_status": "pending_evaluation",
        "item_question_snapshot": "解方程 2x + 3 = 7。",
        "item_standard_answer": "x = 2",
        "item_grading_rules": (
            '{"version": 1, "items": ['
            '{"criterion": "解出 x = 2", "points": 2}]}'
        ),
        "question_content": "解方程 2x + 3 = 7。",
        "student_answer": "移项得 2x = 4，所以 x = 2。",
    }


def history_rows() -> list[dict[str, Any]]:
    """返回本次复习已完成题目的公开行。"""
    return [
        {
            "item_ordinal": 1,
            "item_difficulty": "basic",
            "question_content": "计算 1 + 1。",
            "student_answer": "2",
            "public_feedback": "完全正确。",
        }
    ]


def recent_event_rows() -> list[dict[str, Any]]:
    """返回不带向量的知识点近期事件行。"""
    return [
        {
            "event_id": MEMORY_ID,
            "event_summary": "学生在移项时漏掉符号变化。",
            "event_event_type": "mistake",
            "event_evidence_direction": "negative",
            "event_evidence_strength": "strong",
            "event_source_type": "main",
            "event_source_id": UUID(
                "30000000-0000-4000-8000-000000000001"
            ),
            "event_occurred_at": NOW,
        }
    ]


def profile_row() -> dict[str, Any]:
    """返回启用个性化的精简画像行。"""
    return {
        "user_id": str(USER_ID),
        "education_stage": "high",
        "grade_level": "高二",
        "primary_subject": "math",
        "learning_goal": None,
        "detail_level": "standard",
        "guidance_mode": "hint_first",
        "prefer_examples": True,
        "prefer_formulas": True,
        "prefer_visuals": False,
        "proactive_correction": False,
        "review_reminders": False,
        "personalization_enabled": True,
        "version": 3,
    }


class FakeReviewPool:
    """按查询类型返回复习上下文行，并记录全部只读参数。"""

    def __init__(
        self,
        *,
        session: dict[str, Any] | None = None,
        plan: dict[str, Any] | None = None,
        identity: dict[str, Any] | None = None,
        target: dict[str, Any] | None = None,
        history: list[dict[str, Any]] | None = None,
        events: list[dict[str, Any]] | None = None,
        profile: dict[str, Any] | None = None,
        delay_seconds: float = 0.0,
        error: Exception | None = None,
    ) -> None:
        self.session = session
        self.plan = plan
        self.identity = identity
        self.target = target
        self.history = history or []
        self.events = events or []
        self.profile = profile
        self.delay_seconds = delay_seconds
        self.error = error
        self.fetchrow_calls: list[tuple[str, tuple[Any, ...]]] = []
        self.fetch_calls: list[tuple[str, tuple[Any, ...]]] = []

    async def fetchrow(self, query: str, *args: Any):
        self.fetchrow_calls.append((query, args))
        await self._delay()
        return self._single(query)

    async def fetch(self, query: str, *args: Any):
        self.fetch_calls.append((query, args))
        await self._delay()
        if "feedback_message" in query:
            return self.history
        if "FROM learning_events AS event" in query:
            return self.events
        return []

    async def _delay(self) -> None:
        if self.delay_seconds:
            await asyncio.sleep(self.delay_seconds)
        if self.error is not None:
            raise self.error

    def _single(self, query: str) -> dict[str, Any] | None:
        if "FROM review_sessions AS session" in query:
            return self.session
        if "FROM review_plans AS plan" in query:
            return self.plan
        if "question_snapshot" in query:
            return self.target
        if "FROM review_items AS item" in query:
            return self.identity
        if "FROM user_learning_profiles AS profile" in query:
            return self.profile
        return None


class FakeSearchService:
    """返回固定候选，或按需抛出向量检索错误。"""

    def __init__(
        self,
        candidates: list[MemorySearchCandidate] | None = None,
        *,
        error: Exception | None = None,
    ) -> None:
        self.candidates = candidates or []
        self.error = error
        self.requests: list[Any] = []

    async def search(self, request):
        self.requests.append(request)
        if self.error is not None:
            raise self.error
        return MemorySearchResponse(
            candidates=tuple(self.candidates)
        )


class FakeDetailService:
    """返回固定来源片段，或按需抛出详情错误。"""

    def __init__(
        self,
        responses: dict[UUID, MemoryDetailResponse] | None = None,
        *,
        error: Exception | None = None,
    ) -> None:
        self.responses = responses or {}
        self.error = error
        self.memory_ids: list[UUID] = []

    async def get_detail(self, request):
        self.memory_ids.append(request.memory_id)
        if self.error is not None:
            raise self.error
        detail = self.responses.get(request.memory_id)
        if detail is None:
            raise MemoryDetailNotFound("memory detail not found")
        return detail


def event_candidate(
    *,
    memory_id: UUID = MEMORY_ID,
    summary: str = "学生在移项时漏掉符号变化。",
) -> MemorySearchCandidate:
    """构造一条相关学习事件候选。"""
    return MemorySearchCandidate(
        memory_id=memory_id,
        memory_type="learning_event",
        summary=summary,
        relevance=0.8,
        confidence=0.7,
        source_type="main",
        source_id=UUID("30000000-0000-4000-8000-000000000001"),
        conversation_id=CONVERSATION_ID,
        occurred_at=NOW,
    )


def summary_candidate(
    memory_id: UUID,
) -> MemorySearchCandidate:
    """构造一条相关历史分段摘要候选。"""
    return MemorySearchCandidate(
        memory_id=memory_id,
        memory_type="context_summary_segment",
        summary="主线讨论了移项和合并同类项。",
        relevance=0.6,
        source_type="main",
        conversation_id=CONVERSATION_ID,
        scope_type="main",
        scope_id=CONVERSATION_ID,
        start_position=3,
        end_position=4,
        occurred_at=NOW,
    )


def fragment_detail(memory_id: UUID) -> MemoryDetailResponse:
    """构造一条主线精确来源详情。"""
    return MemoryDetailResponse(
        memory_id=memory_id,
        memory_type="learning_event",
        summary="学生在移项时漏掉符号变化。",
        source_type="main",
        source_id=UUID("30000000-0000-4000-8000-000000000001"),
        conversation_id=CONVERSATION_ID,
        fragments=(
            MemorySourceFragment(
                position=3,
                user_content="移项时符号怎么变？",
                assistant_content="移项要改变符号。",
            ),
        ),
    )


def build_repository(
    pool: FakeReviewPool,
    *,
    search: Any | None = None,
    detail: Any | None = None,
    redis_client: Any | None = None,
    query_timeout_seconds: float = 5.0,
) -> ReviewContextRepository:
    """装配使用只读池替身的复习上下文仓储。"""
    return ReviewContextRepository(
        pool,
        context_repository=RuntimeContextRepository(
            pool,
            redis_client=redis_client,
        ),
        memory_search_service=search,
        memory_detail_service=detail,
        query_timeout_seconds=query_timeout_seconds,
    )


def authorized_pool(**overrides: Any) -> FakeReviewPool:
    """返回一份全部命中的只读数据快照。"""
    values: dict[str, Any] = {
        "session": session_row(),
        "plan": plan_row(),
        "identity": identity_row(),
        "target": target_row(),
        "history": history_rows(),
        "events": recent_event_rows(),
        "profile": profile_row(),
    }
    values.update(overrides)
    return FakeReviewPool(**values)


@pytest.mark.asyncio
async def test_review_context_loads_minimal_generation_context() -> None:
    """出题模式加载知识点、计划、画像、事件、来源和已完成题目。"""
    detail = FakeDetailService({MEMORY_ID: fragment_detail(MEMORY_ID)})
    search = FakeSearchService(
        [event_candidate(), summary_candidate(SUMMARY_MEMORY_ID)]
    )
    pool = authorized_pool()

    context = await build_repository(
        pool,
        search=search,
        detail=detail,
    ).load(review_request())

    assert context.system_rules == REVIEW_CONTEXT_SYSTEM_RULES
    assert context.knowledge_point.canonical_key == (
        "math.high.equation.linear_equation_one_variable"
    )
    assert context.plan.stage == 2
    assert context.session.item_count == 1
    assert context.target_item.ordinal == 2
    assert context.target_item.difficulty == "medium"
    # 出题模式不读取隐藏字段。
    assert context.target_item.standard_answer is None
    assert context.target_item.grading_rules is None
    assert context.target_item.question_content is None
    assert context.profile is not None
    assert context.profile.grade_level == "高二"
    assert [event.summary for event in context.learning_events] == [
        "学生在移项时漏掉符号变化。"
    ]
    # 摘要候选没有可用详情时只保留事件来源，不产生重复片段。
    assert len(context.source_excerpts) == 1
    assert (
        context.source_excerpts[0].question_content
        == "移项时符号怎么变？"
    )
    assert detail.memory_ids == [MEMORY_ID, SUMMARY_MEMORY_ID]
    assert len(context.completed_items) == 1
    assert context.completed_items[0].public_feedback == "完全正确。"
    assert context.degrade_reasons == ()

    session_query, session_args = pool.fetchrow_calls[0]
    assert session_query == REVIEW_SESSION_CONTEXT_SQL
    # 会话编号、用户和会话必须三向同时校验。
    assert session_args == (
        SESSION_ID,
        USER_ID,
        CONVERSATION_ID,
    )
    plan_query, plan_args = pool.fetchrow_calls[1]
    assert plan_query == REVIEW_PLAN_CONTEXT_SQL
    assert plan_args == (PLAN_ID, USER_ID)
    item_calls = [
        (query, args)
        for query, args in pool.fetchrow_calls
        if query == REVIEW_ITEM_IDENTITY_SQL
    ]
    assert len(item_calls) == 1
    assert item_calls[0][1] == (ITEM_ID, SESSION_ID, USER_ID)
    # 向量检索按规范知识点编号精确过滤，并带上知识点作用域。
    search_request = search.requests[0]
    assert search_request.knowledge_point_id == KNOWLEDGE_POINT_ID
    assert search_request.subject == "math"
    assert search_request.education_stage == "high"
    assert search_request.query == "一元一次方程"


@pytest.mark.asyncio
async def test_review_context_loads_evaluation_item_and_student_answer() -> None:
    """评价模式加载可信题面快照、学生答案、标准答案和评分规则。"""
    pool = authorized_pool()

    context = await build_repository(pool).load(
        review_request(mode="review_evaluate")
    )

    item = context.target_item
    assert item.question_content == "解方程 2x + 3 = 7。"
    assert item.standard_answer == "x = 2"
    assert item.grading_rules is not None
    assert item.grading_rules["items"][0]["points"] == 2
    assert item.student_answer == "移项得 2x = 4，所以 x = 2。"
    target_calls = [
        (query, args)
        for query, args in pool.fetchrow_calls
        if query == REVIEW_TARGET_ITEM_SQL
    ]
    assert len(target_calls) == 1
    assert target_calls[0][1] == (ITEM_ID, SESSION_ID, USER_ID)
    # 评价来源必须联表校验消息归属和完成状态。
    assert "answer_message.conversation_id = session.conversation_id" in (
        target_calls[0][0]
    )
    assert "answer_message.status = 'completed'" in target_calls[0][0]


def test_review_context_generation_sql_never_reads_hidden_columns() -> None:
    """出题路径的 SQL 不出现标准答案、评分规则和隐藏理由。"""
    for query in (
        REVIEW_ITEM_IDENTITY_SQL,
        REVIEW_HISTORY_SQL,
        RECENT_KNOWLEDGE_POINT_EVENT_SQL,
        REVIEW_SESSION_CONTEXT_SQL,
        REVIEW_PLAN_CONTEXT_SQL,
    ):
        assert "standard_answer" not in query
        assert "grading_rules" not in query
        assert "evaluation_reason" not in query
        assert "question_snapshot" not in query


def test_review_context_sql_aliases_columns_and_avoids_mode_ambiguity() -> None:
    """所有选中列都必须显式取别名，且不出现裸 mode 列。"""
    for query in (
        REVIEW_SESSION_CONTEXT_SQL,
        REVIEW_PLAN_CONTEXT_SQL,
        REVIEW_TARGET_ITEM_SQL,
        REVIEW_ITEM_IDENTITY_SQL,
        REVIEW_HISTORY_SQL,
        RECENT_KNOWLEDGE_POINT_EVENT_SQL,
    ):
        select_list = query.split("SELECT", 1)[1].split("FROM", 1)[0]
        for line in select_list.strip().splitlines():
            if not line.strip():
                continue
            assert " AS " in line, line
        # 冻结文档第 25 节要求：不出现裸 mode 列，避免与有序聚合
        # 函数同名歧义。
        assert "mode" not in query


@pytest.mark.asyncio
async def test_review_context_rejects_foreign_session_and_plan() -> None:
    """跨用户会话或计划不归属时直接失败，绝不返回上下文。"""
    with pytest.raises(ReviewContextError):
        await build_repository(
            authorized_pool(session=None)
        ).load(review_request())

    with pytest.raises(ReviewContextError):
        await build_repository(
            authorized_pool(plan=None)
        ).load(review_request())

    pool = authorized_pool()
    with pytest.raises(ReviewContextError):
        await build_repository(pool).load(
            review_request(subject="physics")
        )
    # 作用域不一致时不再继续读取题目与记忆。
    assert len(pool.fetchrow_calls) == 2


@pytest.mark.asyncio
async def test_review_context_rejects_missing_or_incomplete_item() -> None:
    """题目不属于复习会话时失败，评价还要求隐藏字段齐全。"""
    with pytest.raises(ReviewContextError):
        await build_repository(
            authorized_pool(identity=None)
        ).load(review_request())

    broken = target_row()
    broken["item_grading_rules"] = None
    with pytest.raises(ReviewContextError):
        await build_repository(
            authorized_pool(target=broken)
        ).load(review_request(mode="review_evaluate"))

    with pytest.raises(ReviewContextError):
        await build_repository(
            authorized_pool(target=None)
        ).load(review_request(mode="review_evaluate"))


@pytest.mark.asyncio
async def test_review_context_rejects_other_modes_and_missing_ids() -> None:
    """主线、旁路或缺少复习编号的请求都不能按复习加载。"""
    pool = authorized_pool()
    repository = build_repository(pool)
    main_request = review_request()

    with pytest.raises(ReviewContextError):
        await repository.load(
            main_request.model_copy(update={"mode": "main"})
        )
    with pytest.raises(ReviewContextError):
        await repository.load(
            main_request.model_copy(
                update={"review_session_id": None}
            )
        )
    with pytest.raises(ReviewContextError):
        await repository.load(
            main_request.model_copy(
                update={"review_item_id": None}
            )
        )
    assert pool.fetchrow_calls == []


@pytest.mark.asyncio
async def test_review_context_degrades_to_knowledge_point_events() -> None:
    """向量不可用时按 knowledge_point_id 读取近期事件与计划来源。"""
    detail = FakeDetailService(
        {TRIGGER_EVENT_ID: fragment_detail(TRIGGER_EVENT_ID)}
    )
    pool = authorized_pool()

    context = await build_repository(
        pool,
        detail=detail,
    ).load(review_request())

    assert context.degrade_reasons == (
        "vector_search_unavailable",
    )
    assert context.learning_events[0].event_type == "mistake"
    assert context.learning_events[0].evidence_direction == "negative"
    event_calls = [
        (query, args)
        for query, args in pool.fetch_calls
        if query == RECENT_KNOWLEDGE_POINT_EVENT_SQL
    ]
    assert len(event_calls) == 1
    assert event_calls[0][1] == (
        USER_ID,
        KNOWLEDGE_POINT_ID,
        MAX_REVIEW_CONTEXT_EVENT_COUNT,
    )
    assert "event.status = 'active'" in event_calls[0][0]
    assert [
        query for query, _ in pool.fetch_calls
        if query == REVIEW_HISTORY_SQL
    ]
    # 计划里的溯源事件是向量不可用时的精确来源，近一次触发优先。
    assert detail.memory_ids == [TRIGGER_EVENT_ID, CREATED_EVENT_ID]
    assert context.source_excerpts[0].answer_content == (
        "移项要改变符号。"
    )


@pytest.mark.asyncio
async def test_review_context_records_vector_search_failure() -> None:
    """向量检索抛错时记录降级原因并继续用数据库事实。"""
    pool = authorized_pool()

    context = await build_repository(
        pool,
        search=FakeSearchService(
            error=MemorySearchError("向量检索不可用")
        ),
    ).load(review_request())

    # 未装配来源详情服务时，降级链会同时记录来源缺失。
    assert context.degrade_reasons == (
        "vector_search_failed",
        "source_detail_unavailable",
    )
    assert len(context.learning_events) == 1


@pytest.mark.asyncio
async def test_review_context_degrades_when_source_detail_unavailable() -> None:
    """来源详情不可用时保留事件摘要，不阻断复习上下文。"""
    pool = authorized_pool()
    search = FakeSearchService([event_candidate()])

    context = await build_repository(
        pool,
        search=search,
    ).load(review_request())

    assert context.source_excerpts == ()
    assert context.degrade_reasons == (
        "source_detail_unavailable",
    )

    failing = await build_repository(
        authorized_pool(),
        search=FakeSearchService([event_candidate()]),
        detail=FakeDetailService(
            error=MemoryDetailError("来源详情不可用")
        ),
    ).load(review_request())

    assert failing.source_excerpts == ()
    assert "source_detail_unavailable" in failing.degrade_reasons


@pytest.mark.asyncio
async def test_review_context_uses_postgresql_when_redis_fails() -> None:
    """Redis 故障时画像回退 PostgreSQL，不影响上下文。"""

    class BrokenRedis:
        async def get(self, _key: str) -> bytes | None:
            raise ConnectionError("redis down")

    pool = authorized_pool()
    context = await build_repository(
        pool,
        redis_client=BrokenRedis(),
    ).load(review_request())

    assert context.profile is not None
    assert context.profile.primary_subject == "math"
    assert context.degrade_reasons == (
        "vector_search_unavailable",
        "source_detail_unavailable",
    )
    profile_queries = [
        query
        for query, _ in pool.fetchrow_calls
        if "FROM user_learning_profiles AS profile" in query
    ]
    assert len(profile_queries) == 2


@pytest.mark.asyncio
async def test_review_context_records_profile_failure() -> None:
    """画像读取失败只降级，不阻断复习上下文。"""

    class BrokenProfileRepository:
        async def load_profile(self, _request):
            raise RuntimeError("profile unavailable")

    context = await ReviewContextRepository(
        authorized_pool(),
        context_repository=BrokenProfileRepository(),
    ).load(review_request())

    assert context.profile is None
    assert "profile_unavailable" in context.degrade_reasons


@pytest.mark.asyncio
async def test_review_context_fails_on_query_timeout() -> None:
    """只读查询超时必须失败，不能带着不完整上下文继续。"""
    pool = authorized_pool(delay_seconds=0.05)

    with pytest.raises(ReviewContextError):
        await build_repository(
            pool,
            query_timeout_seconds=0.01,
        ).load(review_request())


@pytest.mark.asyncio
async def test_review_context_fails_on_database_error() -> None:
    """PostgreSQL 不可用时失败，不返回部分上下文。"""
    pool = authorized_pool(error=RuntimeError("db down"))

    with pytest.raises(ReviewContextError):
        await build_repository(pool).load(review_request())


@pytest.mark.asyncio
async def test_review_context_keeps_sections_within_token_budget() -> None:
    """事件、来源和历史都受冻结预算约束，超预算时记录降级。"""
    long_summary = "知识点" * 400
    events = recent_event_rows() + [
        {
            **recent_event_rows()[0],
            "event_id": UUID(
                "10000000-0000-4000-8000-000000000004"
            ),
            "event_summary": f"第二条{long_summary}",
        }
    ]
    history = [
        {
            "item_ordinal": index,
            "item_difficulty": "basic",
            "question_content": f"第 {index} 题",
            "student_answer": "答案" * 2_000,
            "public_feedback": "反馈",
        }
        for index in (1, 2, 3)
    ]
    pool = authorized_pool(events=events, history=history)

    context = await build_repository(pool).load(review_request())

    assert len(context.learning_events) <= MAX_REVIEW_CONTEXT_EVENT_COUNT
    assert sum(
        estimate_text_tokens(event.summary)
        for event in context.learning_events
    ) <= MAX_REVIEW_CONTEXT_EVENT_TOKENS
    assert sum(
        estimate_text_tokens(item.student_answer)
        for item in context.completed_items
    ) <= MAX_REVIEW_CONTEXT_HISTORY_TOKENS
    assert len(context.completed_items) <= MAX_REVIEW_CONTEXT_HISTORY_COUNT
    assert "context_budget_exhausted" in context.degrade_reasons


@pytest.mark.asyncio
async def test_review_context_caps_single_oversized_excerpt() -> None:
    """单条来源超过预算时截断，而不是整段丢弃。"""
    detail = FakeDetailService(
        {
            MEMORY_ID: MemoryDetailResponse(
                memory_id=MEMORY_ID,
                memory_type="learning_event",
                summary="超长来源。",
                source_type="main",
                fragments=(
                    MemorySourceFragment(
                        position=1,
                        user_content="问题" * 20_000,
                        assistant_content="回答" * 20_000,
                    ),
                ),
            )
        }
    )
    context = await build_repository(
        authorized_pool(),
        search=FakeSearchService([event_candidate()]),
        detail=detail,
    ).load(review_request())

    assert len(context.source_excerpts) == 1
    excerpt = context.source_excerpts[0]
    assert (
        estimate_text_tokens(excerpt.question_content)
        + estimate_text_tokens(excerpt.answer_content)
        <= MAX_REVIEW_CONTEXT_SOURCE_TOKENS
    )
    # 截断后问答都还在，不会只剩问题或只剩回答。
    assert excerpt.question_content.startswith("问题")
    assert excerpt.answer_content.startswith("回答")
    assert len(excerpt.question_content) < 20_000
    assert len(excerpt.answer_content) < 20_000


def test_review_context_profiles_and_rules_stay_within_budget() -> None:
    """固定系统规则和画像上限在预算内，截断只保留前缀。"""
    assert MAX_REVIEW_CONTEXT_PROFILE_TOKENS == 500
    assert MAX_REVIEW_CONTEXT_SOURCE_COUNT == 2
    assert (
        sum(
            estimate_text_tokens(rule)
            for rule in REVIEW_CONTEXT_SYSTEM_RULES
        )
        < MAX_REVIEW_CONTEXT_PROFILE_TOKENS
    )
    assert _trim_text_to_tokens("保留前缀后截断", 2) == "保留"
    assert _trim_text_to_tokens("保留前缀后截断", 0) == ""
    assert _trim_text_to_tokens("短文", 100) == "短文"


def test_review_context_module_never_writes() -> None:
    """仓储模块只读：不出现任何写语句。"""
    import inspect

    from services import review_context_repository

    source = inspect.getsource(review_context_repository)
    for keyword in (
        "INSERT INTO",
        "UPDATE ",
        "DELETE FROM",
        "SET ",
    ):
        assert keyword not in source

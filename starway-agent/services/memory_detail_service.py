"""按已授权记忆 ID 读取有限范围的主线或旁路来源。"""

from typing import Any  # 描述 asyncpg 返回的只读数据库行。
from uuid import UUID  # 校验记忆及其主线、旁路来源标识。

from contracts.memory import (
    MEMORY_DETAIL_MAX_FRAGMENTS,
    MEMORY_REVIEW_EXCERPT_MAX_ITEMS,
    MemoryDetailRequest,
    MemoryDetailResponse,
    MemoryReviewExcerpt,
    MemorySourceFragment,
)  # 校验详情请求和最多十轮的原始来源片段。
from core.runtime_database import RuntimeDatabasePool  # 只用只读连接池查询来源。


LEARNING_EVENT_DETAIL_SQL = """
SELECT
    id,
    summary,
    source_type,
    source_id,
    conversation_id,
    source_agent_run_id,
    occurred_at,
    confidence
FROM learning_events
WHERE user_id = $1::uuid
  AND id = $2::uuid
  AND status = 'active'
  AND (
      conversation_id IS NULL
      OR EXISTS (
          SELECT 1
          FROM conversations
          WHERE conversations.id = learning_events.conversation_id
            AND conversations.user_id = learning_events.user_id
            AND conversations.deleted_at IS NULL
      )
  )
LIMIT 1
"""


CONTEXT_SUMMARY_DETAIL_SQL = """
SELECT
    cs.id,
    cs.scope_type,
    cs.conversation_id,
    cs.side_thread_id,
    COALESCE(main_conversation.id, side_conversation.id) AS owner_conversation_id,
    cs.start_position,
    cs.end_position,
    cs.content,
    cs.updated_at
FROM context_summaries AS cs
LEFT JOIN conversations AS main_conversation
    ON cs.scope_type = 'main'
   AND main_conversation.id = cs.conversation_id
LEFT JOIN side_threads AS side_thread
    ON cs.scope_type = 'side'
   AND side_thread.id = cs.side_thread_id
LEFT JOIN conversations AS side_conversation
    ON side_conversation.id = side_thread.conversation_id
WHERE cs.id = $2::uuid
  AND cs.summary_type = 'segment'
  AND (
      (
          cs.scope_type = 'main'
          AND main_conversation.user_id = $1::uuid
          AND main_conversation.deleted_at IS NULL
      )
      OR
      (
          cs.scope_type = 'side'
          AND side_conversation.user_id = $1::uuid
          AND side_conversation.deleted_at IS NULL
          AND side_thread.deleted_at IS NULL
      )
  )
LIMIT 1
"""


MAIN_RUN_SOURCE_SQL = """
SELECT
    c.id AS conversation_id,
    m.id,
    m.sequence_number,
    m.role,
    m.content
FROM agent_runs AS run
JOIN conversations AS c
    ON c.id = run.conversation_id
JOIN messages AS m
    ON m.id IN (run.user_message_id, run.assistant_message_id)
WHERE run.id = $2::uuid
  AND run.mode = 'main'
  AND c.user_id = $1::uuid
  AND c.deleted_at IS NULL
  AND m.conversation_id = c.id
  AND run.status = 'completed'
  AND m.status = 'completed'
ORDER BY m.sequence_number ASC
LIMIT 2
"""


MAIN_MESSAGE_SOURCE_SQL = """
SELECT
    c.id AS conversation_id,
    m.id,
    m.sequence_number,
    m.role,
    m.content
FROM messages AS m
JOIN conversations AS c
    ON c.id = m.conversation_id
WHERE m.id = $2::uuid
  AND c.user_id = $1::uuid
  AND c.deleted_at IS NULL
  AND m.status = 'completed'
LIMIT 1
"""


MAIN_RANGE_SOURCE_SQL = """
SELECT
    m.id,
    m.sequence_number,
    m.role,
    m.content
FROM messages AS m
JOIN conversations AS c
    ON c.id = m.conversation_id
WHERE c.id = $1::uuid
  AND c.user_id = $2::uuid
  AND c.deleted_at IS NULL
  AND m.status = 'completed'
  AND m.sequence_number BETWEEN $3::bigint AND $4::bigint
ORDER BY m.sequence_number ASC
LIMIT 20
"""


REVIEW_SOURCE_SQL = """
SELECT
    item.ordinal AS ordinal,
    session.conversation_id AS conversation_id,
    question_message.content AS question_content,
    answer_message.content AS student_answer,
    feedback_message.content AS public_feedback
FROM review_items AS item
INNER JOIN review_sessions AS session
    ON session.id = item.review_session_id
INNER JOIN conversations AS conversation
    ON conversation.id = session.conversation_id
INNER JOIN messages AS question_message
    ON question_message.id = item.question_message_id
INNER JOIN messages AS answer_message
    ON answer_message.id = item.answer_message_id
INNER JOIN messages AS feedback_message
    ON feedback_message.id = item.feedback_message_id
WHERE session.id = $2::uuid
  AND session.user_id = $1::uuid
  AND session.deleted_at IS NULL
  AND conversation.user_id = $1::uuid
  AND conversation.conversation_type = 'review'
  AND conversation.deleted_at IS NULL
  AND ($3::uuid IS NULL OR conversation.id = $3::uuid)
  AND item.status = 'completed'
  AND question_message.conversation_id = session.conversation_id
  AND answer_message.conversation_id = session.conversation_id
  AND feedback_message.conversation_id = session.conversation_id
  AND question_message.status = 'completed'
  AND answer_message.status = 'completed'
  AND feedback_message.status = 'completed'
ORDER BY item.ordinal ASC
LIMIT 3
"""


REVIEW_ANCHOR_SOURCE_SQL = """
SELECT
    item.ordinal AS ordinal,
    question_message.content AS question_content,
    answer_message.content AS student_answer,
    feedback_message.content AS public_feedback
FROM review_items AS item
INNER JOIN review_sessions AS session
    ON session.id = item.review_session_id
INNER JOIN conversations AS conversation
    ON conversation.id = session.conversation_id
INNER JOIN messages AS question_message
    ON question_message.id = item.question_message_id
INNER JOIN messages AS answer_message
    ON answer_message.id = item.answer_message_id
INNER JOIN messages AS feedback_message
    ON feedback_message.id = item.feedback_message_id
WHERE session.user_id = $1::uuid
  AND conversation.user_id = $1::uuid
  AND conversation.conversation_type = 'review'
  AND conversation.deleted_at IS NULL
  AND session.deleted_at IS NULL
  AND conversation.id = $2::uuid
  AND item.feedback_message_id = $3::uuid
  AND item.status = 'completed'
  AND question_message.conversation_id = session.conversation_id
  AND answer_message.conversation_id = session.conversation_id
  AND feedback_message.conversation_id = session.conversation_id
  AND question_message.status = 'completed'
  AND answer_message.status = 'completed'
  AND feedback_message.status = 'completed'
LIMIT 1
"""


SIDE_INTERACTION_SOURCE_SQL = """
SELECT
    c.id AS conversation_id,
    st.id AS side_thread_id,
    si.id,
    si.turn_number,
    si.question_content,
    si.answer_content
FROM side_interactions AS si
JOIN side_threads AS st
    ON st.id = si.side_thread_id
JOIN conversations AS c
    ON c.id = st.conversation_id
WHERE si.id = $2::uuid
  AND c.user_id = $1::uuid
  AND c.deleted_at IS NULL
  AND st.deleted_at IS NULL
LIMIT 1
"""


SIDE_RANGE_SOURCE_SQL = """
SELECT
    si.turn_number,
    si.question_content,
    si.answer_content
FROM side_interactions AS si
JOIN side_threads AS st
    ON st.id = si.side_thread_id
JOIN conversations AS c
    ON c.id = st.conversation_id
WHERE st.id = $1::uuid
  AND c.user_id = $2::uuid
  AND c.deleted_at IS NULL
  AND st.deleted_at IS NULL
  AND si.turn_number BETWEEN $3::bigint AND $4::bigint
  AND char_length(btrim(si.answer_content)) > 0
ORDER BY si.turn_number ASC
LIMIT 10
"""


class MemoryDetailError(RuntimeError):
    """记忆详情数据库查询不可用。"""


class MemoryDetailNotFound(MemoryDetailError):
    """记忆不存在、已隐藏或不属于当前用户。"""


class MemoryDetailService:
    """不信任调用方提供的来源字段，只以用户和记忆 ID 定位。"""

    def __init__(self, pool: RuntimeDatabasePool) -> None:
        self._pool = pool

    async def get_detail(
        self,
        request: MemoryDetailRequest,
    ) -> MemoryDetailResponse:
        """先验证记忆归属，再读取不超过十轮原文。"""
        try:
            event = await self._pool.fetchrow(
                LEARNING_EVENT_DETAIL_SQL,
                request.user_id,
                request.memory_id,
            )
            if event is not None:
                return await self._learning_event_detail(request, event)
            summary = await self._pool.fetchrow(
                CONTEXT_SUMMARY_DETAIL_SQL,
                request.user_id,
                request.memory_id,
            )
            if summary is None:
                raise MemoryDetailNotFound("memory detail not found")
            return await self._summary_detail(request, summary)
        except MemoryDetailError:
            raise
        except Exception as exc:
            raise MemoryDetailError("memory detail temporarily unavailable") from exc

    async def _learning_event_detail(
        self,
        request: MemoryDetailRequest,
        event: Any,
    ) -> MemoryDetailResponse:
        source_type = str(event["source_type"])
        source_id = _optional_uuid(event["source_id"])
        conversation_id = _optional_uuid(event["conversation_id"])
        run_id = _optional_uuid(event["source_agent_run_id"])
        fragments: tuple[MemorySourceFragment, ...] = ()
        review_excerpts: tuple[MemoryReviewExcerpt, ...] = ()
        if source_type == "main":
            rows = await self._main_event_rows(request, source_id, run_id)
            fragments = _pair_main_rows(rows)
        elif source_type == "side":
            row = await self._side_event_row(request, source_id)
            if row is not None and str(row["answer_content"]).strip():
                fragments = (
                    MemorySourceFragment(
                        position=int(row["turn_number"]),
                        user_content=str(row["question_content"]),
                        assistant_content=str(row["answer_content"]),
                    ),
                )
            if row is not None:
                conversation_id = _uuid(row["conversation_id"])
        elif source_type == "review":
            rows = await self._review_event_rows(
                request,
                source_id,
                conversation_id,
            )
            review_excerpts = _review_excerpts(rows)
            if rows:
                conversation_id = _uuid(
                    rows[0]["conversation_id"]
                )
        return MemoryDetailResponse(
            memory_id=request.memory_id,
            memory_type="learning_event",
            summary=str(event["summary"]),
            source_type=source_type,
            source_id=source_id,
            conversation_id=conversation_id,
            source_agent_run_id=run_id,
            fragments=fragments[:MEMORY_DETAIL_MAX_FRAGMENTS],
            review_excerpts=review_excerpts,
        )

    async def _review_event_rows(
        self,
        request: MemoryDetailRequest,
        source_id: UUID | None,
        conversation_id: UUID | None,
    ) -> list[Any]:
        """复习来源只按复习会话联表校验后读取公开字段。"""
        if source_id is None:
            return []
        return await self._pool.fetch(
            REVIEW_SOURCE_SQL,
            request.user_id,
            source_id,
            conversation_id,
        )

    async def _main_event_rows(
        self,
        request: MemoryDetailRequest,
        source_id: UUID | None,
        run_id: UUID | None,
    ) -> list[Any]:
        if run_id is not None:
            rows = await self._pool.fetch(
                MAIN_RUN_SOURCE_SQL,
                request.user_id,
                run_id,
            )
            if rows:
                return rows
        if source_id is None:
            return []
        source = await self._pool.fetchrow(
            MAIN_MESSAGE_SOURCE_SQL,
            request.user_id,
            source_id,
        )
        if source is None:
            return []
        position = int(source["sequence_number"])
        return await self._pool.fetch(
            MAIN_RANGE_SOURCE_SQL,
            source["conversation_id"],
            request.user_id,
            max(1, position - 1),
            position + 1,
        )

    async def _side_event_row(
        self,
        request: MemoryDetailRequest,
        source_id: UUID | None,
    ) -> Any | None:
        if source_id is None:
            return None
        return await self._pool.fetchrow(
            SIDE_INTERACTION_SOURCE_SQL,
            request.user_id,
            source_id,
        )

    async def _summary_detail(
        self,
        request: MemoryDetailRequest,
        row: Any,
    ) -> MemoryDetailResponse:
        scope_type = str(row["scope_type"])
        start = int(row["start_position"])
        end = int(row["end_position"])
        if scope_type == "main":
            rows = await self._pool.fetch(
                MAIN_RANGE_SOURCE_SQL,
                row["conversation_id"],
                request.user_id,
                start,
                end,
            )
            fragments = _pair_main_rows(rows)
            scope_id = _uuid(row["conversation_id"])
        else:
            scope_id = _uuid(row["side_thread_id"])
            rows = await self._pool.fetch(
                SIDE_RANGE_SOURCE_SQL,
                scope_id,
                request.user_id,
                start,
                end,
            )
            fragments = tuple(
                MemorySourceFragment(
                    position=int(source["turn_number"]),
                    user_content=str(source["question_content"]),
                    assistant_content=str(source["answer_content"]),
                )
                for source in rows
            )
        return MemoryDetailResponse(
            memory_id=request.memory_id,
            memory_type="context_summary_segment",
            summary=str(row["content"]),
            source_type=scope_type,
            conversation_id=_optional_uuid(row["owner_conversation_id"]),
            scope_type=scope_type,
            scope_id=scope_id,
            start_position=start,
            end_position=end,
            fragments=fragments[:MEMORY_DETAIL_MAX_FRAGMENTS],
        )


def _review_excerpts(
    rows: list[Any],
) -> tuple[MemoryReviewExcerpt, ...]:
    """只保留公开题目、学生答案和公开反馈三项白名单字段。"""
    excerpts: list[MemoryReviewExcerpt] = []
    for row in rows:
        question_content = str(row["question_content"]).strip()
        public_feedback = str(row["public_feedback"]).strip()
        if not question_content or not public_feedback:
            continue
        excerpts.append(
            MemoryReviewExcerpt(
                ordinal=int(row["ordinal"]),
                question_content=question_content,
                student_answer=str(row["student_answer"] or ""),
                public_feedback=public_feedback,
            )
        )
    return tuple(excerpts[:MEMORY_REVIEW_EXCERPT_MAX_ITEMS])


async def load_review_anchor(
    pool: RuntimeDatabasePool,
    *,
    user_id: UUID,
    conversation_id: UUID,
    anchor_message_id: UUID,
) -> MemoryReviewExcerpt | None:
    """按复习会话与公开反馈锚点读取一条白名单摘录。

    复习追问的上下文只复用任务 15 的复习公开来源：授权条件同样是"复习属于该
    用户、会话类型是 review、题目已结算、三条消息都已写回"，字段同样只有题号、
    公开题目、学生答案和公开反馈。隐藏标准答案、评分规则、内部理由与模型原始
    结果都不在查询里，因此不可能被读进追问上下文。
    """
    row = await pool.fetchrow(
        REVIEW_ANCHOR_SOURCE_SQL,
        user_id,
        conversation_id,
        anchor_message_id,
    )
    if row is None:
        return None
    excerpts = _review_excerpts([row])
    return excerpts[0] if excerpts else None


def _pair_main_rows(rows: list[Any]) -> tuple[MemorySourceFragment, ...]:
    fragments: list[MemorySourceFragment] = []
    pending_question: tuple[int, str] | None = None
    for row in rows:
        role = str(row["role"])
        position = int(row["sequence_number"])
        content = str(row["content"])
        if role == "user":
            pending_question = (position, content)
            continue
        if role != "assistant" or pending_question is None:
            continue
        question_position, question_content = pending_question
        if position != question_position + 1:
            pending_question = None
            continue
        if not content.strip():
            pending_question = None
            continue
        fragments.append(
            MemorySourceFragment(
                position=question_position,
                user_content=question_content,
                assistant_content=content,
            )
        )
        pending_question = None
    return tuple(fragments)


def _uuid(value: Any) -> UUID:
    return value if isinstance(value, UUID) else UUID(str(value))


def _optional_uuid(value: Any) -> UUID | None:
    return None if value is None else _uuid(value)

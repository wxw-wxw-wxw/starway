"""按用户与学习范围检索 pgvector 中的长期记忆。"""

import json  # 将固定的来源排除范围作为安全 JSONB 参数传入 SQL。
from typing import Any  # 描述 asyncpg 返回的只读记录。
from uuid import UUID  # 以 PostgreSQL UUID 参数强制用户和来源隔离。

from core.runtime_database import RuntimeDatabasePool  # 仅使用只读查询连接池。
from contracts.memory import (
    MEMORY_EMBEDDING_MODEL,
    MEMORY_EMBEDDING_VERSION,
    MEMORY_SEARCH_MAX_LIMIT,
    MemorySearchCandidate,
    MemorySearchRequest,
    MemorySearchResponse,
)  # 校验跨服务搜索输入与不含向量的候选输出。
from services.memory_embedding_service import (
    MemoryEmbeddingError,
    MemoryEmbeddingService,
)  # 生成与文档向量兼容的查询向量。


LEARNING_EVENT_SEARCH_SQL = """
SELECT
    id,
    summary,
    confidence,
    source_type,
    source_id,
    conversation_id,
    source_agent_run_id,
    occurred_at,
    embedding <=> $8::vector AS distance
FROM learning_events
WHERE user_id = $1::uuid
  AND status = 'active'
  AND ($2::text IS NULL OR subject = $2::text)
  AND ($3::text IS NULL OR education_stage = $3::text)
  AND ($4::text IS NULL OR knowledge_point_key = $4::text)
  AND ($10::uuid IS NULL OR knowledge_point_id = $10::uuid)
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
  AND NOT COALESCE(
      source_id = ANY($5::uuid[])
      OR source_agent_run_id = ANY($5::uuid[]),
      FALSE
  )
  AND embedding IS NOT NULL
  AND embedding_model = $6::text
  AND embedding_version = $7::text
ORDER BY embedding <=> $8::vector ASC, occurred_at DESC, id ASC
LIMIT $9::integer
"""


CONTEXT_SUMMARY_SEARCH_SQL = """
SELECT
    cs.id,
    cs.scope_type,
    cs.conversation_id,
    cs.side_thread_id,
    COALESCE(main_conversation.id, side_conversation.id) AS owner_conversation_id,
    cs.start_position,
    cs.end_position,
    cs.content,
    cs.updated_at AS occurred_at,
    cs.embedding <=> $7::vector AS distance
FROM context_summaries AS cs
LEFT JOIN conversations AS main_conversation
    ON cs.scope_type = 'main'
   AND main_conversation.id = cs.conversation_id
LEFT JOIN side_threads AS side_thread
    ON cs.scope_type = 'side'
   AND side_thread.id = cs.side_thread_id
LEFT JOIN conversations AS side_conversation
    ON side_conversation.id = side_thread.conversation_id
WHERE cs.summary_type = 'segment'
  AND cs.embedding IS NOT NULL
  AND cs.embedding_model = $5::text
  AND cs.embedding_version = $6::text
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
  AND (
      $2::text IS NULL
      OR COALESCE(main_conversation.subject, side_conversation.subject) = $2::text
  )
  AND (
      $3::text IS NULL
      OR COALESCE(
          main_conversation.education_stage,
          side_conversation.education_stage
      ) = $3::text
  )
  AND NOT EXISTS (
      SELECT 1
      FROM jsonb_to_recordset($4::jsonb) AS excluded(
          scope_type text,
          scope_id uuid,
          start_position bigint,
          end_position bigint
      )
      WHERE excluded.scope_type = cs.scope_type
        AND excluded.scope_id = COALESCE(cs.conversation_id, cs.side_thread_id)
        AND excluded.start_position <= cs.end_position
        AND excluded.end_position >= cs.start_position
  )
ORDER BY cs.embedding <=> $7::vector ASC, cs.updated_at DESC, cs.id ASC
LIMIT $8::integer
"""


class MemorySearchError(RuntimeError):
    """记忆向量不可用或只读搜索失败。"""


class MemorySearchService:
    """在数据库排序前执行所有可用的用户与状态过滤。"""

    def __init__(
        self,
        pool: RuntimeDatabasePool,
        embedding_service: MemoryEmbeddingService,
    ) -> None:
        self._pool = pool
        self._embedding_service = embedding_service

    async def search(self, request: MemorySearchRequest) -> MemorySearchResponse:
        """返回不超过请求上限的学习事件和历史分段候选。"""
        try:
            embedded_query = await self._embedding_service.embed_query(
                request.query
            )
            vector_literal = _vector_literal(embedded_query.vector)
            excluded_source_ids = list(request.excluded_source_ids)
            excluded_ranges = json.dumps(
                [item.model_dump(mode="json") for item in request.excluded_ranges],
                separators=(",", ":"),
            )
            source_limit = min(request.limit * 2, MEMORY_SEARCH_MAX_LIMIT * 2)
            event_rows = await self._pool.fetch(
                LEARNING_EVENT_SEARCH_SQL,
                request.user_id,
                request.subject,
                request.education_stage,
                request.knowledge_point_key,
                excluded_source_ids,
                embedded_query.model,
                embedded_query.version,
                vector_literal,
                source_limit,
                request.knowledge_point_id,
            )
            summary_rows = await self._pool.fetch(
                CONTEXT_SUMMARY_SEARCH_SQL,
                request.user_id,
                request.subject,
                request.education_stage,
                excluded_ranges,
                embedded_query.model,
                embedded_query.version,
                vector_literal,
                source_limit,
            )
        except MemoryEmbeddingError as exc:
            raise MemorySearchError("记忆向量服务暂不可用") from exc
        except Exception as exc:
            raise MemorySearchError("记忆搜索暂不可用") from exc

        try:
            candidates = [
                *_learning_event_candidates(event_rows),
                *_summary_candidates(summary_rows),
            ]
            candidates.sort(
                key=lambda candidate: (
                    candidate.relevance,
                    candidate.occurred_at,
                    str(candidate.memory_id),
                ),
                reverse=True,
            )
            deduplicated: list[MemorySearchCandidate] = []
            seen_memory_ids: set[UUID] = set()
            for candidate in candidates:
                if candidate.memory_id in seen_memory_ids:
                    continue
                seen_memory_ids.add(candidate.memory_id)
                deduplicated.append(candidate)
                if len(deduplicated) >= request.limit:
                    break
            return MemorySearchResponse(candidates=tuple(deduplicated))
        except Exception as exc:
            raise MemorySearchError("记忆搜索结果无效") from exc


def _learning_event_candidates(
    rows: list[Any],
) -> list[MemorySearchCandidate]:
    candidates: list[MemorySearchCandidate] = []
    for row in rows:
        candidates.append(
            MemorySearchCandidate(
                memory_id=_uuid(row["id"]),
                memory_type="learning_event",
                summary=str(row["summary"]),
                relevance=_relevance(row["distance"]),
                confidence=(
                    None
                    if row["confidence"] is None
                    else float(row["confidence"])
                ),
                source_type=str(row["source_type"]),
                source_id=_optional_uuid(row["source_id"]),
                conversation_id=_optional_uuid(row["conversation_id"]),
                source_agent_run_id=_optional_uuid(row["source_agent_run_id"]),
                occurred_at=row["occurred_at"],
            )
        )
    return candidates


def _summary_candidates(rows: list[Any]) -> list[MemorySearchCandidate]:
    candidates: list[MemorySearchCandidate] = []
    for row in rows:
        scope_type = str(row["scope_type"])
        scope_id = (
            row["conversation_id"]
            if scope_type == "main"
            else row["side_thread_id"]
        )
        candidates.append(
            MemorySearchCandidate(
                memory_id=_uuid(row["id"]),
                memory_type="context_summary_segment",
                summary=str(row["content"]),
                relevance=_relevance(row["distance"]),
                source_type=scope_type,
                conversation_id=_optional_uuid(row["owner_conversation_id"]),
                scope_type=scope_type,
                scope_id=_uuid(scope_id),
                start_position=int(row["start_position"]),
                end_position=int(row["end_position"]),
                occurred_at=row["occurred_at"],
            )
        )
    return candidates


def _uuid(value: Any) -> UUID:
    return value if isinstance(value, UUID) else UUID(str(value))


def _optional_uuid(value: Any) -> UUID | None:
    return None if value is None else _uuid(value)


def _relevance(distance: Any) -> float:
    value = 1.0 - float(distance)
    return max(0.0, min(1.0, value))


def _vector_literal(vector: tuple[float, ...]) -> str:
    return "[" + ",".join(format(value, ".9g") for value in vector) + "]"

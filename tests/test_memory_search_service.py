"""用户记忆 pgvector 搜索服务的过滤、排序与安全测试。"""

import json  # 检查固定上下文排除范围作为 JSONB 参数传入。
from datetime import UTC, datetime  # 构造带时区的学习记忆时间。
from uuid import UUID  # 构造确定性的数据库记忆标识。

import pytest  # 运行异步搜索服务。
from httpx import ASGITransport, AsyncClient  # 在不启动网络端口的情况下测试 Runtime 内部接口。

from contracts.memory import MemoryExcludedRange, MemorySearchRequest  # 构造记忆搜索请求。
from contracts.memory import MemorySearchResponse  # 构造安全的内部记忆候选响应。
from core.runtime_config import AgentRuntimeSettings  # 为记忆接口设置独立共享密钥。
from core.runtime_security import AGENT_RUNTIME_TOKEN_HEADER  # 使用 Runtime 内部鉴权请求头。
from runtime_app import create_runtime_app  # 验证记忆接口的鉴权与错误映射。
from services.memory_embedding_service import MemoryEmbeddingResult  # 模拟查询向量生成结果。
from services.memory_search_service import (  # 测试数据库过滤和候选转换。
    CONTEXT_SUMMARY_SEARCH_SQL,
    LEARNING_EVENT_SEARCH_SQL,
    MemorySearchService,
)


class FakeEmbeddingService:
    """提供固定的 1024 维查询向量。"""

    async def embed_query(self, _text: str) -> MemoryEmbeddingResult:
        return MemoryEmbeddingResult(
            vector=(0.1,) * 1024,
            model="text-embedding-v4",
            version="g7-v1",
            dimensions=1024,
        )


class FakeMemoryPool:
    """保存 SQL 和参数，返回可控的学习事件与摘要行。"""

    def __init__(self) -> None:
        self.fetch_calls: list[tuple[str, tuple[object, ...]]] = []
        self.event_rows: list[dict[str, object]] = []
        self.summary_rows: list[dict[str, object]] = []

    async def fetch(self, query: str, *args: object) -> list[dict[str, object]]:
        self.fetch_calls.append((query, args))
        return (
            self.event_rows
            if query == LEARNING_EVENT_SEARCH_SQL
            else self.summary_rows
        )


def _event_row(
    *,
    memory_id: UUID,
    distance: float,
    source_id: UUID | None,
) -> dict[str, object]:
    return {
        "id": memory_id,
        "summary": "学生在受力分析中遗漏了方向条件。",
        "confidence": 0.75,
        "source_type": "main",
        "source_id": source_id,
        "conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
        "source_agent_run_id": None,
        "occurred_at": datetime(2026, 9, 13, tzinfo=UTC),
        "distance": distance,
    }


@pytest.mark.asyncio
async def test_memory_search_filters_and_merges_without_exposing_vectors() -> None:
    """按用户条件检索事件和历史分段，限制条数且不输出向量。"""
    pool = FakeMemoryPool()
    event_id = UUID("10000000-0000-4000-8000-000000000001")
    second_event_id = UUID("10000000-0000-4000-8000-000000000002")
    source_id = UUID("30000000-0000-4000-8000-000000000001")
    pool.event_rows = [
        _event_row(memory_id=event_id, distance=0.2, source_id=source_id),
        _event_row(memory_id=second_event_id, distance=0.3, source_id=source_id),
    ]
    pool.summary_rows = [
        {
            "id": UUID("40000000-0000-4000-8000-000000000001"),
            "scope_type": "side",
            "conversation_id": None,
            "side_thread_id": UUID("50000000-0000-4000-8000-000000000001"),
            "owner_conversation_id": UUID("20000000-0000-4000-8000-000000000001"),
            "start_position": 1,
            "end_position": 5,
            "content": "学生追问了方向分解的判断方法。",
            "occurred_at": datetime(2026, 9, 12, tzinfo=UTC),
            "distance": 0.1,
        }
    ]
    user_id = UUID("60000000-0000-4000-8000-000000000001")
    request = MemorySearchRequest(
        user_id=user_id,
        query="如何做受力方向分析？",
        limit=3,
        subject="physics",
        education_stage="high",
        knowledge_point_key="force-analysis",
        excluded_source_ids=(source_id,),
        excluded_ranges=(
            MemoryExcludedRange(
                scope_type="side",
                scope_id=UUID("50000000-0000-4000-8000-000000000001"),
                start_position=1,
                end_position=2,
            ),
        ),
    )

    response = await MemorySearchService(pool, FakeEmbeddingService()).search(request)

    assert [candidate.memory_id for candidate in response.candidates] == [
        UUID("40000000-0000-4000-8000-000000000001"),
        event_id,
        second_event_id,
    ]
    assert all(
        "vector" not in candidate.model_dump()
        for candidate in response.candidates
    )
    event_query, event_args = pool.fetch_calls[0]
    summary_query, summary_args = pool.fetch_calls[1]
    assert "WHERE user_id = $1::uuid" in event_query
    assert "status = 'active'" in event_query
    assert "embedding_model = $6::text" in event_query
    assert event_args[0] == user_id
    assert event_args[3] == "force-analysis"
    assert event_args[4] == [source_id]
    assert "jsonb_to_recordset($4::jsonb)" in summary_query
    assert "cs.embedding_model = $5::text" in summary_query
    assert "cs.embedding_version = $6::text" in summary_query
    assert "cs.embedding <=> $7::vector AS distance" in summary_query
    assert "ORDER BY cs.embedding <=> $7::vector" in summary_query
    assert "LIMIT $8::integer" in summary_query
    assert summary_args[0] == user_id
    assert json.loads(str(summary_args[3])) == [
        {
            "scope_type": "side",
            "scope_id": "50000000-0000-4000-8000-000000000001",
            "start_position": 1,
            "end_position": 2,
        }
    ]


@pytest.mark.asyncio
async def test_memory_search_keeps_separate_events_from_same_source() -> None:
    """ID 去重不能把同一回答产生的不同知识点事件误合并。"""
    pool = FakeMemoryPool()
    source_id = UUID("30000000-0000-4000-8000-000000000001")
    pool.event_rows = [
        _event_row(
            memory_id=UUID("10000000-0000-4000-8000-000000000001"),
            distance=0.2,
            source_id=source_id,
        ),
        _event_row(
            memory_id=UUID("10000000-0000-4000-8000-000000000002"),
            distance=0.3,
            source_id=source_id,
        ),
    ]
    request = MemorySearchRequest(
        user_id=UUID("60000000-0000-4000-8000-000000000001"),
        query="受力分析",
        limit=5,
    )

    response = await MemorySearchService(pool, FakeEmbeddingService()).search(request)

    assert len(response.candidates) == 2


def test_memory_search_default_limit_and_rejects_invalid_limits() -> None:
    """搜索默认返回三条，最多五条，避免模型无界读取长期记忆。"""
    base = {"user_id": "60000000-0000-4000-8000-000000000001", "query": "查询"}

    assert MemorySearchRequest.model_validate(base).limit == 3
    assert MemorySearchRequest.model_validate({**base, "limit": 5}).limit == 5
    with pytest.raises(ValueError):
        MemorySearchRequest.model_validate({**base, "limit": 6})
    with pytest.raises(ValueError):
        MemorySearchRequest.model_validate({**base, "limit": 0})


@pytest.mark.asyncio
async def test_memory_search_filters_by_canonical_knowledge_point_id() -> None:
    """复习检索按规范知识点编号精确过滤，文本键只作为兼容参数。"""
    pool = FakeMemoryPool()
    knowledge_point_id = UUID("70000000-0000-4000-8000-000000000001")
    request = MemorySearchRequest(
        user_id=UUID("60000000-0000-4000-8000-000000000001"),
        query="一元一次方程",
        limit=5,
        subject="math",
        education_stage="high",
        knowledge_point_id=knowledge_point_id,
    )

    await MemorySearchService(pool, FakeEmbeddingService()).search(request)

    event_query, event_args = pool.fetch_calls[0]
    assert (
        "AND ($10::uuid IS NULL OR knowledge_point_id = $10::uuid)"
        in event_query
    )
    # 编号为空表示不做知识点过滤，不会退化成按文本键匹配。
    assert event_args[9] == knowledge_point_id
    assert event_args[3] is None

    await MemorySearchService(pool, FakeEmbeddingService()).search(
        MemorySearchRequest(
            user_id=request.user_id,
            query="一元一次方程",
        )
    )
    assert pool.fetch_calls[-2][1][9] is None


@pytest.mark.asyncio
async def test_memory_search_internal_endpoint_requires_shared_secret() -> None:
    """记忆候选接口必须验证 Go Runtime 凭证并返回不含向量的契约。"""
    shared_secret = "test-memory-runtime-secret-0123456789"

    class StaticSearchService:
        async def search(self, _request: MemorySearchRequest) -> MemorySearchResponse:
            return MemorySearchResponse(candidates=())

    app = create_runtime_app(
        AgentRuntimeSettings(shared_secret=shared_secret),
        memory_search_service=StaticSearchService(),
    )
    transport = ASGITransport(app=app)
    async with AsyncClient(
        transport=transport,
        base_url="http://runtime-test",
    ) as client:
        request_body = {
            "user_id": "60000000-0000-4000-8000-000000000001",
            "query": "受力分析",
        }
        unauthorized = await client.post(
            "/internal/v1/memory/search",
            json=request_body,
        )
        authorized = await client.post(
            "/internal/v1/memory/search",
            json=request_body,
            headers={AGENT_RUNTIME_TOKEN_HEADER: shared_secret},
        )

    assert unauthorized.status_code == 401
    assert authorized.status_code == 200
    assert authorized.json() == {"candidates": []}

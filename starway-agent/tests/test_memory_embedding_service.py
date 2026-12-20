"""用户记忆 Embedding 服务的输入、输出与预算测试。"""

from collections.abc import Sequence  # 为模拟 Embedding 客户端标注向量类型。

import pytest  # 验证异步服务错误边界。
from pydantic import ValidationError  # 验证运行时记忆配置拒绝错误模型规格。

from core.runtime_config import AgentRuntimeMemorySettings  # 使用固定的记忆向量配置。
from services.memory_embedding_service import (  # 测试文档向量和查询向量的生成。
    MemoryEmbeddingError,
    MemoryEmbeddingService,
)


class FakeEmbeddingClient:
    """记录 query/document 调用并返回可控向量。"""

    def __init__(self, dimensions: int = 1024) -> None:
        self.dimensions = dimensions
        self.query_texts: list[str] = []
        self.document_batches: list[list[str]] = []

    def embed_query(self, text: str) -> Sequence[float]:
        self.query_texts.append(text)
        return [0.25] * self.dimensions

    def embed_documents(self, texts: list[str]) -> Sequence[Sequence[float]]:
        self.document_batches.append(texts)
        return [[0.5] * self.dimensions for _ in texts]


@pytest.mark.asyncio
async def test_embedding_service_uses_query_and_document_modes() -> None:
    """查询和文档使用不同 SDK 方法，结果携带固定模型元数据。"""
    settings = AgentRuntimeMemorySettings.from_environment(
        {"MEMORY_EMBEDDING_BATCH_SIZE": "2"}
    )
    client = FakeEmbeddingClient()
    service = MemoryEmbeddingService(client, settings)

    query = await service.embed_query("解释牛顿第二定律")
    documents = await service.embed_documents(("事件一", "事件二", "历史摘要"))

    assert client.query_texts == ["解释牛顿第二定律"]
    assert client.document_batches == [["事件一", "事件二"], ["历史摘要"]]
    assert query.model == "text-embedding-v4"
    assert query.version == "g7-v1"
    assert query.dimensions == 1024
    assert len(query.vector) == 1024
    assert len(documents) == 3
    assert all(len(result.vector) == 1024 for result in documents)


@pytest.mark.asyncio
async def test_embedding_service_rejects_empty_and_over_budget_text() -> None:
    """空文本和超过配置 Token 预算的内容不得调用模型。"""
    settings = AgentRuntimeMemorySettings.from_environment(
        {"MEMORY_EMBEDDING_MAX_INPUT_TOKENS": "10"}
    )
    client = FakeEmbeddingClient()
    service = MemoryEmbeddingService(client, settings)

    with pytest.raises(MemoryEmbeddingError):
        await service.embed_query("  ")
    with pytest.raises(MemoryEmbeddingError):
        await service.embed_query("word " * 20)

    assert client.query_texts == []


@pytest.mark.asyncio
async def test_embedding_service_rejects_invalid_vectors() -> None:
    """返回维数不符或包含 NaN 的向量不得进入数据库契约。"""
    settings = AgentRuntimeMemorySettings.from_environment({})
    wrong_dimension_service = MemoryEmbeddingService(
        FakeEmbeddingClient(dimensions=768),
        settings,
    )
    with pytest.raises(MemoryEmbeddingError, match="维数"):
        await wrong_dimension_service.embed_query("查询")

    class NonFiniteEmbeddingClient(FakeEmbeddingClient):
        def embed_query(self, text: str) -> Sequence[float]:
            return [float("nan")] * 1024

    non_finite_service = MemoryEmbeddingService(
        NonFiniteEmbeddingClient(),
        settings,
    )
    with pytest.raises(MemoryEmbeddingError, match="无效数值"):
        await non_finite_service.embed_query("查询")


def test_memory_settings_reject_non_frozen_embedding_model() -> None:
    """向量模型和维数不能与数据库中固定的 pgvector 列规格分离。"""
    with pytest.raises(ValidationError):
        AgentRuntimeMemorySettings(embedding_model="text-embedding-v3")
    with pytest.raises(ValidationError):
        AgentRuntimeMemorySettings(embedding_dimensions=768)

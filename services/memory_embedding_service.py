"""生成用户记忆所需的查询向量和文档向量。"""

import asyncio  # 将同步 Embedding SDK 调用移出事件循环并施加超时。
from dataclasses import dataclass  # 返回不可变向量结果和模型版本。
from math import isfinite  # 拒绝模型返回的 NaN 或无穷向量值。
from typing import Protocol, Sequence  # 定义可替换的最小向量模型接口。

from core.runtime_config import AgentRuntimeMemorySettings  # 读取向量模型、维度和输入预算。
from services.token_budget import estimate_text_tokens  # 使用 Runtime 共用的保守 Token 估算。


MEMORY_EMBEDDING_VERSION = "g7-v1"


class MemoryEmbeddingError(RuntimeError):
    """向量服务不可用、输入超限或返回数据无效。"""


class MemoryEmbeddingClient(Protocol):
    """支持查询和文档两种用途的同步向量模型客户端。"""

    def embed_query(self, text: str) -> Sequence[float]:
        """生成单条查询向量。"""

    def embed_documents(self, texts: list[str]) -> Sequence[Sequence[float]]:
        """批量生成文档向量。"""


@dataclass(frozen=True)
class MemoryEmbeddingResult:
    """向量和可持久化的模型、维度版本信息。"""

    vector: tuple[float, ...]

    model: str

    version: str

    dimensions: int


class MemoryEmbeddingService:
    """校验向量输入输出，不记录或持久化原文及向量。"""

    def __init__(
        self,
        client: MemoryEmbeddingClient,
        settings: AgentRuntimeMemorySettings,
    ) -> None:
        if settings.embedding_dimensions != 1024:
            raise ValueError("记忆向量维数必须为 1024")
        if settings.embedding_model != "text-embedding-v4":
            raise ValueError("不支持的记忆向量模型")
        self._client = client
        self._settings = settings

    @property
    def max_input_tokens(self) -> int:
        """Expose the real input limit for the tool's no-IO preflight."""
        return self._settings.embedding_max_input_tokens

    async def embed_query(self, text: str) -> MemoryEmbeddingResult:
        """以 query 类型生成单条查询向量。"""
        self._validate_text(text)
        try:
            raw_vector = await asyncio.wait_for(
                asyncio.to_thread(self._client.embed_query, text),
                timeout=self._settings.embedding_timeout_seconds,
            )
        except asyncio.TimeoutError as exc:
            raise MemoryEmbeddingError("记忆查询向量生成超时") from exc
        except Exception as exc:
            raise MemoryEmbeddingError("记忆查询向量生成失败") from exc
        return self._result(raw_vector)

    async def embed_documents(
        self,
        texts: Sequence[str],
    ) -> tuple[MemoryEmbeddingResult, ...]:
        """以 document 类型按配置批量生成向量。"""
        if not texts:
            raise MemoryEmbeddingError("文档向量输入不能为空")
        normalized = tuple(texts)
        for text in normalized:
            self._validate_text(text)

        results: list[MemoryEmbeddingResult] = []
        batch_size = self._settings.embedding_batch_size
        for offset in range(0, len(normalized), batch_size):
            batch = list(normalized[offset : offset + batch_size])
            try:
                raw_vectors = await asyncio.wait_for(
                    asyncio.to_thread(self._client.embed_documents, batch),
                    timeout=self._settings.embedding_timeout_seconds,
                )
            except asyncio.TimeoutError as exc:
                raise MemoryEmbeddingError("记忆文档向量生成超时") from exc
            except Exception as exc:
                raise MemoryEmbeddingError("记忆文档向量生成失败") from exc
            try:
                result_count = len(raw_vectors)
            except TypeError as exc:
                raise MemoryEmbeddingError("文档向量响应格式无效") from exc
            if result_count != len(batch):
                raise MemoryEmbeddingError("记忆文档向量数量不匹配")
            results.extend(self._result(vector) for vector in raw_vectors)
        return tuple(results)

    def _validate_text(self, text: str) -> None:
        if not isinstance(text, str) or not text.strip():
            raise MemoryEmbeddingError("记忆向量文本不能为空")
        if estimate_text_tokens(text) > self._settings.embedding_max_input_tokens:
            raise MemoryEmbeddingError("记忆向量文本超过输入 Token 上限")

    def _result(self, raw_vector: Sequence[float]) -> MemoryEmbeddingResult:
        try:
            raw_dimensions = len(raw_vector)
        except TypeError as exc:
            raise MemoryEmbeddingError("记忆向量格式无效") from exc
        if raw_dimensions != self._settings.embedding_dimensions:
            raise MemoryEmbeddingError("记忆向量维数与配置不匹配")
        try:
            vector = tuple(float(value) for value in raw_vector)
        except (TypeError, ValueError, OverflowError) as exc:
            raise MemoryEmbeddingError("记忆向量包含无效数值") from exc
        if any(not isfinite(value) for value in vector):
            raise MemoryEmbeddingError("记忆向量包含无效数值")
        return MemoryEmbeddingResult(
            vector=vector,
            model=self._settings.embedding_model,
            version=MEMORY_EMBEDDING_VERSION,
            dimensions=self._settings.embedding_dimensions,
        )

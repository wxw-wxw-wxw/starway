"""以保守语义相似度判断新问题是否明显偏离当前 Pin。"""

import re  # 识别“第几步”等依赖当前 Pin 的指代表达。
from collections import OrderedDict  # 缓存有界数量的 Pin 向量，避免重复计算。
from math import sqrt  # 计算向量余弦相似度。
from typing import Literal, Protocol  # 描述检测结果和最小依赖接口。

from contracts.agent_runtime import AgentRuntimeRequest
from services.memory_embedding_service import MemoryEmbeddingService
from services.runtime_context_repository import (
    RuntimeContextRepository,
    RuntimePinnedMemory,
)


PinDriftAssessmentCode = Literal[
    "pin_drift",
    "pin_related",
]

PIN_DRIFT_RELATED_SIMILARITY_THRESHOLD = 0.25
PIN_DRIFT_PIN_VECTOR_CACHE_SIZE = 128

_PIN_REFERENCE_PHRASES = (
    "这一步",
    "那一步",
    "这个公式",
    "那个公式",
    "该公式",
    "刚才",
    "刚刚",
    "上面",
    "上述",
    "前面",
    "你提到",
    "这里",
    "这部分",
    "其中",
    "继续",
)


class PinDriftContextRepository(Protocol):
    """仅读取当前请求授权范围内的 Pin。"""

    async def load_pin(
        self,
        request: AgentRuntimeRequest,
    ) -> RuntimePinnedMemory | None:
        """返回请求边界内的完整 Pin。"""


class PinDriftDetector:
    """判断问题是否明显偏离 Pin；检测异常由调用方按无提示处理。"""

    def __init__(
        self,
        context_repository: PinDriftContextRepository,
        embedding_service: MemoryEmbeddingService,
        *,
        related_similarity_threshold: float = (
            PIN_DRIFT_RELATED_SIMILARITY_THRESHOLD
        ),
        pin_vector_cache_size: int = (
            PIN_DRIFT_PIN_VECTOR_CACHE_SIZE
        ),
    ) -> None:
        if not 0 <= related_similarity_threshold <= 1:
            raise ValueError(
                "related_similarity_threshold 必须在 0 到 1 之间"
            )
        if pin_vector_cache_size < 1:
            raise ValueError(
                "pin_vector_cache_size 必须大于 0"
            )

        self._context_repository = context_repository
        self._embedding_service = embedding_service
        self._related_similarity_threshold = (
            related_similarity_threshold
        )
        self._pin_vector_cache_size = pin_vector_cache_size
        self._pin_vectors: OrderedDict[
            tuple[str, int, int],
            tuple[float, ...],
        ] = OrderedDict()

    async def assess(
        self,
        request: AgentRuntimeRequest,
    ) -> PinDriftAssessmentCode | None:
        """返回漂移或相关信号；无 Pin 时不产生信号。"""
        pin = await self._context_repository.load_pin(request)
        if pin is None:
            return None

        question = request.message.content
        if _references_pinned_context(question):
            return "pin_related"

        question_embedding = await self._embedding_service.embed_query(
            question
        )
        pin_vector = await self._pin_vector(pin)
        if (
            question_embedding.model != pin_vector[0]
            or question_embedding.version != pin_vector[1]
            or question_embedding.dimensions != len(pin_vector[2])
        ):
            return None

        similarity = _cosine_similarity(
            question_embedding.vector,
            pin_vector[2],
        )
        if similarity < self._related_similarity_threshold:
            return "pin_drift"
        return "pin_related"

    async def _pin_vector(
        self,
        pin: RuntimePinnedMemory,
    ) -> tuple[str, str, tuple[float, ...]]:
        """按 Pin 与消息版本复用向量；替换 Pin 后自然生成新缓存键。"""
        key = (
            str(pin.id),
            pin.version,
            pin.message_version,
        )
        cached = self._pin_vectors.get(key)
        if cached is not None:
            self._pin_vectors.move_to_end(key)
            return cached

        embedded_pin = await self._embedding_service.embed_query(
            pin.message_content
        )
        value = (
            embedded_pin.model,
            embedded_pin.version,
            embedded_pin.vector,
        )
        self._pin_vectors[key] = value
        self._pin_vectors.move_to_end(key)
        while len(self._pin_vectors) > self._pin_vector_cache_size:
            self._pin_vectors.popitem(last=False)
        return value


def _references_pinned_context(question: str) -> bool:
    """对明确的上下文指代采取保守相关判断，避免误提醒。"""
    normalized = question.strip()
    if any(phrase in normalized for phrase in _PIN_REFERENCE_PHRASES):
        return True
    return re.search(
        r"第(?:[一二三四五六七八九十百0-9]+)步",
        normalized,
    ) is not None


def _cosine_similarity(
    left: tuple[float, ...],
    right: tuple[float, ...],
) -> float:
    """计算内部比较值；调用链不序列化或记录该值。"""
    if not left or len(left) != len(right):
        raise ValueError("偏离检测向量维数无效")
    left_norm = sqrt(sum(value * value for value in left))
    right_norm = sqrt(sum(value * value for value in right))
    if left_norm == 0 or right_norm == 0:
        raise ValueError("偏离检测向量范数无效")
    return sum(
        left_value * right_value
        for left_value, right_value in zip(left, right)
    ) / (left_norm * right_norm)
